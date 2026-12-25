package backupmetadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
)

// KratosBcryptCost is the bcrypt cost of install/kratos.yml.tmpl
// (hashers.bcrypt.cost). Kratos reads the cost from the hash it is handed, so
// a hash from a file could ask for far more work than this server's sign-ins
// do; a test keeps the number equal to the template's.
const KratosBcryptCost = 12

// loginHashUsable reports whether a password hash from an uploaded file may
// become an identity's password: bcrypt ($2a$, $2b$ or $2y$) at no more than
// KratosBcryptCost. Any other scheme, or a higher cost, is not imported.
func loginHashUsable(hash string) bool {
	if len(hash) != 60 || !(strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$") || strings.HasPrefix(hash, "$2y$")) {
		return false
	}
	cost, err := bcrypt.Cost([]byte(hash))
	return err == nil && cost <= KratosBcryptCost
}

// passwordlessIdentityCreator is implemented by a Kratos client that can
// create an identity with no credential. Optional, so the KratosClient
// interface other callers implement doesn't change.
type passwordlessIdentityCreator interface {
	CreateIdentityWithoutPassword(ctx context.Context, traits kratosclient.AdminTraits) (string, error)
}

// identityOutcome is what creating the sign-in identity of an account from an
// uploaded file did.
type identityOutcome struct {
	// id is the identity this run created, "" when it created none.
	id string
	// withPassword: the identity holds the password hash of the file.
	withPassword bool
	// note says why the account can't sign in with its old password yet.
	note string
}

// resetLinkNote is the login note of an account that needs a reset link.
func resetLinkNote(why, username string) string {
	return fmt.Sprintf("%s — issue a reset link: jabali user password %s --link", why, username)
}

// createUploadedIdentity creates the sign-in identity of the account an
// uploaded file's bundle created, and only ever that: the traits come from the
// new panel row, the password from the file's hash when loginHashUsable. An
// identity that already exists for the email is never touched or linked.
func createUploadedIdentity(ctx context.Context, d Deps, traits kratosclient.AdminTraits, hash string) identityOutcome {
	if d.KratosClient == nil {
		return identityOutcome{}
	}
	reset := func(why string) identityOutcome {
		return identityOutcome{note: resetLinkNote(why, traits.Username)}
	}
	existing, err := d.KratosClient.IdentityIDByEmail(ctx, traits.Email)
	if err != nil {
		return reset(fmt.Sprintf("kratos lookup failed (%v), so no identity was created", err))
	}
	if existing != "" {
		return reset("a sign-in identity with this email already exists on this server and was left as it is")
	}
	if loginHashUsable(hash) {
		id, cerr := d.KratosClient.CreateIdentityWithPassword(ctx, traits, hash)
		switch {
		case errors.Is(cerr, kratosclient.ErrIdentityExisted):
			return reset("a sign-in identity with this email already exists on this server and was left as it is")
		case cerr != nil:
			return reset(fmt.Sprintf("identity create failed (%v)", cerr))
		}
		return identityOutcome{id: id, withPassword: true}
	}
	pc, ok := d.KratosClient.(passwordlessIdentityCreator)
	if !ok {
		return reset("the old password hash isn't one this server accepts")
	}
	id, cerr := pc.CreateIdentityWithoutPassword(ctx, traits)
	switch {
	case errors.Is(cerr, kratosclient.ErrIdentityExisted):
		return reset("a sign-in identity with this email already exists on this server and was left as it is")
	case cerr != nil:
		return reset(fmt.Sprintf("identity create failed (%v)", cerr))
	}
	return identityOutcome{id: id, note: resetLinkNote("the old password hash isn't one this server accepts, so the identity has no password", traits.Username)}
}

// exportedIdentityHasSecondFactor reports whether the identity exported into
// the bundle held a TOTP, WebAuthn or recovery-code credential.
func exportedIdentityHasSecondFactor(raw string) bool {
	var id struct {
		Credentials map[string]json.RawMessage `json:"credentials"`
	}
	if json.Unmarshal([]byte(raw), &id) != nil {
		return false
	}
	for _, kind := range []string{"totp", "webauthn", "lookup_secret"} {
		if _, ok := id.Credentials[kind]; ok {
			return true
		}
	}
	return false
}
