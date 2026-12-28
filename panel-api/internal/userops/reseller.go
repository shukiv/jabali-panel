package userops

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var (
	ErrResellerIsAdmin          = errors.New("userops: an admin account cannot be a reseller")
	ErrResellerIsCustomer       = errors.New("userops: a reseller customer cannot become a reseller")
	ErrResellerNoUsername       = errors.New("userops: reseller account has no username")
	ErrNotReseller              = errors.New("userops: account is not a reseller")
	ErrResellerHasCustomers     = errors.New("userops: reseller has customers")
	ErrResellerPackageUnlimited = errors.New("userops: reseller package has an unlimited quota")
	ErrPackageNotAllowed        = repository.ErrPackageNotAllowed
	ErrCustomerNeedsPackage     = repository.ErrCustomerNeedsPackage
	ErrResellerQuotaExceeded    = errors.New("userops: reseller quota exceeded")
	// ErrPackageOwnerMismatch: a reseller's own package was given to an
	// account that is not that reseller's customer. It is the repository
	// sentinel, so the users trigger's translated error matches it too.
	ErrPackageOwnerMismatch = repository.ErrPackageOwnerMismatch
	// ErrResellerOwnedPackage: a reseller's own package cannot be on an
	// allowed list (a base is always an admin package).
	ErrResellerOwnedPackage = repository.ErrPackageIsResellerOwned
	// ErrCustomerOnResellerPackage: a customer cannot be detached while it is
	// on one of its reseller's own packages.
	ErrCustomerOnResellerPackage = errors.New("userops: customer is on its reseller's own package")
	// ErrResellerPackageInUse: a reseller's own package still has accounts on it.
	ErrResellerPackageInUse = errors.New("userops: a reseller package is still in use")
)

// PackageOwnerMismatchError names the package and the reseller that owns it.
// It never carries an id. errors.Is(err, ErrPackageOwnerMismatch) is true.
type PackageOwnerMismatchError struct {
	Package  string
	Reseller string
}

func (e *PackageOwnerMismatchError) Error() string {
	return fmt.Sprintf("package %q belongs to reseller %s; only that reseller's customers can use it", e.Package, e.Reseller)
}

func (e *PackageOwnerMismatchError) Is(target error) bool { return target == ErrPackageOwnerMismatch }

// CheckPackageOwner is the one ownership check before a write of
// users.package_id: a package owned by reseller R is allowed only for an
// account whose parent is R. parentUserID is the account's reseller, nil for
// an account without one. A package that does not exist is not this check's
// business (ValidatePackage answers that).
func CheckPackageOwner(ctx context.Context, d Deps, packageID string, parentUserID *string) error {
	if packageID == "" {
		return nil
	}
	if d.Packages == nil {
		return ErrDeps
	}
	p, err := d.Packages.FindByID(ctx, packageID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: load package: %v", ErrInternal, err)
	}
	if p.OwnerResellerID == nil || (parentUserID != nil && *parentUserID == *p.OwnerResellerID) {
		return nil
	}
	return &PackageOwnerMismatchError{Package: p.Name, Reseller: resellerNameOf(ctx, d, *p.OwnerResellerID)}
}

// resellerNameOf returns the reseller's quoted username for a message, never its id.
func resellerNameOf(ctx context.Context, d Deps, resellerID string) string {
	if d.Users != nil {
		if r, err := d.Users.FindByID(ctx, resellerID); err == nil && r != nil && r.Username != nil && *r.Username != "" {
			return fmt.Sprintf("%q", *r.Username)
		}
	}
	return "(account not found)"
}

// mapOwnedPackagesErr turns the repository's refusals to drop a reseller's
// own packages into userops sentinels with a message that says what to do.
func mapOwnedPackagesErr(err error, reseller *models.User) error {
	var inUse *repository.PackageInUseError
	switch {
	case errors.As(err, &inUse):
		return fmt.Errorf("%w: %d account(s) are on a package %s made; move them to an admin package first", ErrResellerPackageInUse, inUse.Users, usernameOf(reseller))
	case errors.Is(err, repository.ErrResellerHasCustomers):
		return fmt.Errorf("%w: %s", ErrResellerHasCustomers, usernameOf(reseller))
	}
	return err
}

func MakeReseller(ctx context.Context, d Deps, user *models.User) error {
	if user == nil || d.Resellers == nil {
		return ErrDeps
	}
	if user.IsAdmin {
		return ErrResellerIsAdmin
	}
	if user.ParentUserID != nil {
		return ErrResellerIsCustomer
	}
	if user.Username == nil || *user.Username == "" {
		return ErrResellerNoUsername
	}
	if user.IsReseller {
		q, err := d.Resellers.GetQuota(ctx, user.ID)
		if err != nil {
			return err
		}
		q.ResellerID = user.ID
		return d.Resellers.SetQuota(ctx, q)
	}
	if err := d.Resellers.SetIsReseller(ctx, user.ID, true); err != nil {
		return fmt.Errorf("make %s a reseller: %w", usernameOf(user), err)
	}
	return d.Resellers.SetQuota(ctx, models.ResellerQuota{ResellerID: user.ID})
}

func UnmakeReseller(ctx context.Context, d Deps, user *models.User) error {
	if user == nil || d.Resellers == nil {
		return ErrDeps
	}
	if !user.IsReseller || user.IsAdmin {
		return ErrNotReseller
	}
	n, err := d.Resellers.CountCustomers(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("count customers of %s: %w", usernameOf(user), err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %s", ErrResellerHasCustomers, usernameOf(user))
	}
	// One transaction: re-check the customers under the reseller lock, delete
	// the reseller's own packages (refused while any is in use), clear the flag.
	if err := d.Resellers.UnmakeReseller(ctx, user.ID); err != nil {
		return fmt.Errorf("unmake %s a reseller: %w", usernameOf(user), mapOwnedPackagesErr(err, user))
	}
	return nil
}

func SetResellerQuota(ctx context.Context, d Deps, reseller *models.User, q models.ResellerQuota) error {
	if reseller == nil || d.Resellers == nil {
		return ErrDeps
	}
	if !reseller.IsReseller || reseller.IsAdmin {
		return ErrNotReseller
	}
	q.ResellerID = reseller.ID
	return d.Resellers.SetQuota(ctx, q)
}

func SetResellerPackages(ctx context.Context, d Deps, reseller *models.User, packageIDs []string) error {
	if reseller == nil || d.Resellers == nil || d.Packages == nil {
		return ErrDeps
	}
	if !reseller.IsReseller || reseller.IsAdmin {
		return ErrNotReseller
	}
	for _, id := range packageIDs {
		p, err := d.Packages.FindByID(ctx, id)
		if err != nil {
			return fmt.Errorf("load package %q for reseller %s: %w", id, usernameOf(reseller), err)
		}
		if p.OwnerResellerID != nil {
			return fmt.Errorf("%w: %q is a reseller's own package; an allowed package must be an admin package", ErrResellerOwnedPackage, p.Name)
		}
		if p.DiskQuotaMB == 0 || p.BandwidthQuotaMB == 0 {
			return fmt.Errorf("%w: %s", ErrResellerPackageUnlimited, p.Name)
		}
	}
	return d.Resellers.SetAllowedPackages(ctx, reseller.ID, packageIDs)
}

// noticeOwnerChange tells a customer its API tokens were revoked because its
// owner changed. The repository revoked them in the owner-change transaction;
// a failed notice only costs the message, so it is logged, not returned.
func noticeOwnerChange(ctx context.Context, d Deps, customer *models.User) {
	if d.Notify == nil {
		return
	}
	_, err := d.Notify.Publish(ctx, notifications.Envelope{
		EventKind: "account.api_tokens.revoked",
		Severity:  "warning",
		Title:     "API tokens revoked",
		Body:      "Your API tokens were revoked because your account changed owner. Create new ones in API tokens.",
		Deeplink:  "/jabali-panel/api-tokens",
		UserID:    customer.ID,
	})
	if err != nil && d.Log != nil {
		d.Log.Warn("owner change notice failed", "user_id", customer.ID, "err", err)
	}
}

func AttachCustomer(ctx context.Context, d Deps, reseller, customer *models.User) error {
	if reseller == nil || customer == nil || d.Resellers == nil {
		return ErrDeps
	}
	alreadyOwned := customer.ParentUserID != nil && *customer.ParentUserID == reseller.ID
	err := d.Resellers.AttachCustomer(ctx, reseller.ID, customer.ID)
	switch {
	case errors.Is(err, repository.ErrCustomerNeedsPackage):
		return fmt.Errorf("%w: %s has no hosting package; give it one of %s's packages (jabali reseller show %s) and attach again", ErrCustomerNeedsPackage, usernameOf(customer), usernameOf(reseller), usernameOf(reseller))
	case errors.Is(err, repository.ErrQuotaAccounts), errors.Is(err, repository.ErrQuotaDisk), errors.Is(err, repository.ErrQuotaBandwidth):
		return fmt.Errorf("%w: attach %s to %s: %v", ErrResellerQuotaExceeded, usernameOf(customer), usernameOf(reseller), err)
	case errors.Is(err, repository.ErrPackageUnlimited):
		return fmt.Errorf("%w: attach %s to %s: %v", ErrResellerPackageUnlimited, usernameOf(customer), usernameOf(reseller), err)
	case err != nil:
		return fmt.Errorf("attach %s to %s: %w", usernameOf(customer), usernameOf(reseller), err)
	default:
		if !alreadyOwned {
			noticeOwnerChange(ctx, d, customer)
		}
		return nil
	}
}

func DetachCustomer(ctx context.Context, d Deps, customer *models.User) error {
	if customer == nil || d.Resellers == nil {
		return ErrDeps
	}
	if customer.ParentUserID == nil {
		return nil
	}
	const fix = "move the account to an admin package first"
	if customer.PackageID != nil && *customer.PackageID != "" && d.Packages != nil {
		p, err := d.Packages.FindByID(ctx, *customer.PackageID)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("load the package of %s: %w", usernameOf(customer), err)
		}
		if err == nil && p.OwnerResellerID != nil {
			return fmt.Errorf("%w: %s is on package %q, which its reseller made; %s", ErrCustomerOnResellerPackage, usernameOf(customer), p.Name, fix)
		}
	}
	if err := d.Resellers.SetParent(ctx, customer.ID, nil); err != nil {
		// The users trigger refused: the package changed after the check above.
		if errors.Is(err, repository.ErrPackageOwnerMismatch) {
			return fmt.Errorf("%w: %s is on a package its reseller made; %s", ErrCustomerOnResellerPackage, usernameOf(customer), fix)
		}
		return fmt.Errorf("detach %s from reseller: %w", usernameOf(customer), err)
	}
	noticeOwnerChange(ctx, d, customer)
	return nil
}

func usernameOf(u *models.User) string {
	if u != nil && u.Username != nil && *u.Username != "" {
		return *u.Username
	}
	return "account without username"
}
