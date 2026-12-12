package hostedsvc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Store wraps the service's SQLite database. One box, one file
// (/var/lib/jabalihosted/svc.db in production); nightly dumps go off-box —
// a lost DB means every issued token is unrecoverable and every fleet cert
// dies at its next renewal.
type Store struct {
	db      *sql.DB
	now     func() time.Time
	issueMu sync.Mutex
}

var (
	ErrNotFound     = errors.New("hostedsvc: not found")
	ErrCodeInvalid  = errors.New("hostedsvc: code invalid or expired")
	ErrCodeAttempts = errors.New("hostedsvc: too many attempts for this code")
	// ErrCodeWrong is a live code compared and not matched. It is also an
	// ErrCodeInvalid.
	ErrCodeWrong          = fmt.Errorf("%w: wrong code", ErrCodeInvalid)
	ErrCodeSourceAttempts = errors.New("hostedsvc: too many attempts from this source for this code")
	ErrEmailCap           = errors.New("hostedsvc: label cap reached for this email")
	ErrLabelRevoked       = errors.New("hostedsvc: label revoked")
	ErrRateLimited        = errors.New("hostedsvc: rate limited")
)

const (
	codeTTL                = 15 * time.Minute
	codeMaxAttempts        = 8 // 6-digit code + 15 min TTL: cap kills brute force
	codeSourceMaxAttempts  = 3
	emailLabelCap          = 10
	registerMinGap         = 60 * time.Second // resend throttle per email
	registerEmailHourlyCap = 2
	reclaimAfterMove       = 7 * 24 * time.Hour
)

type rateLimitError struct {
	retryAfterSeconds int
}

func (e *rateLimitError) Error() string { return ErrRateLimited.Error() }
func (e *rateLimitError) Unwrap() error { return ErrRateLimited }

func retryAfterSeconds(d time.Duration) int {
	if d <= 0 {
		return 1
	}
	return int((d + time.Second - 1) / time.Second)
}

const schema = `
CREATE TABLE IF NOT EXISTS labels (
  label      TEXT PRIMARY KEY,
  ipv4       TEXT NOT NULL,
  email      TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL,
  moved_at   INTEGER,          -- source IP stopped matching at this time
  revoked_at INTEGER,
  checked_in_at INTEGER        -- first heartbeat/ACME call from the box
);
CREATE INDEX IF NOT EXISTS ix_labels_email ON labels(email);
CREATE INDEX IF NOT EXISTS ix_labels_ipv4  ON labels(ipv4);
CREATE TABLE IF NOT EXISTS email_codes (
  email      TEXT PRIMARY KEY,
  code_hash  TEXT NOT NULL,
  expires_at INTEGER NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  sent_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS email_code_sources (
  email       TEXT NOT NULL,
  source_ipv4 TEXT NOT NULL,
  attempts    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(email, source_ipv4)
);
CREATE TABLE IF NOT EXISTS email_code_issue_limits (
  email            TEXT PRIMARY KEY,
  latest_sent_at   INTEGER NOT NULL,
  previous_sent_at INTEGER
);
CREATE TABLE IF NOT EXISTS audit (
  at     INTEGER NOT NULL,
  actor  TEXT NOT NULL,      -- email, label, or "admin"
  action TEXT NOT NULL,
  detail TEXT NOT NULL
);
`

// NewStore opens (and migrates) the SQLite database at path.
func NewStore(db *sql.DB) (*Store, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("init schema: %w", err)
	}
	if err := backfillCodeIssueLimits(db); err != nil {
		return nil, fmt.Errorf("backfill code issue limits: %w", err)
	}
	if err := addCheckedInAt(db); err != nil {
		return nil, fmt.Errorf("migrate checked_in_at: %w", err)
	}
	return &Store{db: db, now: time.Now}, nil
}

func backfillCodeIssueLimits(db *sql.DB) error {
	if _, err := db.Exec(`WITH ranked AS (
		SELECT actor AS email, at, ROW_NUMBER() OVER (PARTITION BY actor ORDER BY at DESC, rowid DESC) AS rn
		FROM audit WHERE action = 'register'
	), recent AS (
		SELECT email,
			MAX(CASE WHEN rn = 1 THEN at END) AS latest_sent_at,
			MAX(CASE WHEN rn = 2 THEN at END) AS previous_sent_at
		FROM ranked WHERE rn <= 2 GROUP BY email
	)
	INSERT OR IGNORE INTO email_code_issue_limits(email, latest_sent_at, previous_sent_at)
	SELECT email, latest_sent_at, previous_sent_at FROM recent`); err != nil {
		return err
	}
	_, err := db.Exec(`INSERT OR IGNORE INTO email_code_issue_limits(email, latest_sent_at, previous_sent_at)
		SELECT email, sent_at, NULL FROM email_codes`)
	return err
}

// addCheckedInAt adds labels.checked_in_at to a database created before the
// column existed (CREATE TABLE IF NOT EXISTS never alters an existing table).
// Rows whose box already heartbeated (last_seen moved past created_at) are
// backfilled, so a label in real use is never treated as abandoned and
// reissued by claim.
func addCheckedInAt(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('labels')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == "checked_in_at" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if _, err := db.Exec(`ALTER TABLE labels ADD COLUMN checked_in_at INTEGER`); err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE labels SET checked_in_at = last_seen WHERE last_seen > created_at`)
	return err
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// NewToken mints the caller-held secret and its stored hash.
func NewToken() (raw, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	raw = hex.EncodeToString(b)
	return raw, hashToken(raw), nil
}

// NewCode mints a 6-digit verification code.
func NewCode() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	n := (uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])) % 1000000
	return fmt.Sprintf("%06d", n), nil
}

// PutCode stores a fresh code for the email, enforcing resend and hourly issuance limits.
func (s *Store) PutCode(email, code string) error {
	s.issueMu.Lock()
	defer s.issueMu.Unlock()
	now := s.now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin code issue: %w", err)
	}
	defer tx.Rollback()
	var latest int64
	var previous sql.NullInt64
	err = tx.QueryRow(`SELECT latest_sent_at, previous_sent_at FROM email_code_issue_limits WHERE email = ?`, email).Scan(&latest, &previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read code issue history: %w", err)
	}
	hasHistory := err == nil
	if !hasHistory {
		var sentAt int64
		err := tx.QueryRow(`SELECT sent_at FROM email_codes WHERE email = ?`, email).Scan(&sentAt)
		if err == nil {
			latest = sentAt
			hasHistory = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read legacy code issue time: %w", err)
		}
	}
	var retryAfter int64
	if hasHistory {
		gapWait := int64(registerMinGap.Seconds()) - (now - latest)
		if gapWait > retryAfter {
			retryAfter = gapWait
		}
	}
	cutoff := now - int64(time.Hour.Seconds())
	recent := 0
	if hasHistory && latest > cutoff {
		recent++
	}
	if hasHistory && previous.Valid && previous.Int64 > cutoff {
		recent++
	}
	if recent >= registerEmailHourlyCap {
		hourWait := int64(time.Hour.Seconds()) - (now - previous.Int64)
		if hourWait > retryAfter {
			retryAfter = hourWait
		}
	}
	if retryAfter > 0 {
		return &rateLimitError{retryAfterSeconds: int(retryAfter)}
	}
	var prior any
	if hasHistory {
		prior = latest
	}
	if _, err := tx.Exec(`INSERT INTO email_code_issue_limits(email, latest_sent_at, previous_sent_at) VALUES(?,?,?)
		ON CONFLICT(email) DO UPDATE SET previous_sent_at = email_code_issue_limits.latest_sent_at,
		latest_sent_at = excluded.latest_sent_at`, email, now, prior); err != nil {
		return fmt.Errorf("update code issue history: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO email_codes(email, code_hash, expires_at, attempts, sent_at)
		VALUES(?,?,?,0,?)
		ON CONFLICT(email) DO UPDATE SET code_hash=excluded.code_hash,
		  expires_at=excluded.expires_at, attempts=0, sent_at=excluded.sent_at`,
		email, hashToken(code), now+int64(codeTTL.Seconds()), now); err != nil {
		return fmt.Errorf("store verification code: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM email_code_sources WHERE email = ?`, email); err != nil {
		return fmt.Errorf("reset source code attempts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit code issue: %w", err)
	}
	return nil
}

// ConsumeCode verifies a code for the email. Every try burns an attempt
// before the code is compared, in one conditional UPDATE that also returns the
// code and this try's count, so tries running at the same time cannot get
// past codeMaxAttempts between them; the cap (or expiry) invalidates the
// code, so a 6-digit space cannot be brute-forced inside the TTL. A wrong
// code is ErrCodeWrong, or ErrCodeAttempts on the last try. A matching code
// is deleted, and only one try can delete it.
func (s *Store) ConsumeCode(email, sourceIPv4, code string) error {
	var sourceAttempts int
	if err := s.db.QueryRow(`SELECT attempts FROM email_code_sources WHERE email = ? AND source_ipv4 = ?`, email, sourceIPv4).Scan(&sourceAttempts); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read source code attempts: %w", err)
	}
	if sourceAttempts >= codeSourceMaxAttempts {
		return ErrCodeSourceAttempts
	}
	now := s.now().Unix()
	var hash string
	var attempts int64
	err := s.db.QueryRow(`UPDATE email_codes SET attempts = attempts+1
		WHERE email = ? AND expires_at >= ? AND attempts < ?
		RETURNING code_hash, attempts`, email, now, codeMaxAttempts).Scan(&hash, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCodeInvalid // no code, expired, or out of attempts
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(hashToken(code))) != 1 {
		_, err := s.db.Exec(`INSERT INTO email_code_sources(email, source_ipv4, attempts) VALUES(?,?,1)
			ON CONFLICT(email, source_ipv4) DO UPDATE SET attempts = attempts + 1`, email, sourceIPv4)
		if err != nil {
			return fmt.Errorf("record source code attempt: %w", err)
		}
		if attempts >= codeMaxAttempts {
			if _, err := s.db.Exec(`DELETE FROM email_codes WHERE email = ? AND code_hash = ?`, email, hash); err != nil {
				return fmt.Errorf("burn exhausted code: %w", err)
			}
			return ErrCodeAttempts
		}
		return ErrCodeWrong
	}
	res, err := s.db.Exec(`DELETE FROM email_codes WHERE email = ? AND code_hash = ?`, email, hash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrCodeInvalid // another try consumed it first
	}
	return nil
}

// Label is one issued hostname.
type Label struct {
	Label     string
	IPv4      string
	Email     string
	CreatedAt time.Time
	LastSeen  time.Time
	Revoked   bool
}

// CreateLabel inserts a new label bound to a verified email, enforcing the
// per-email cap. Returns ErrEmailCap when the cap is hit.
func (s *Store) CreateLabel(label, ipv4, email, tokenHash string) error {
	cutoff := s.now().Add(-labelReissueHold).Unix()
	// Remove a stale revoked row before inserting a fresh row for its name.
	// The old token hash disappears with the row and cannot authorize actions.
	if _, err := s.db.Exec(`DELETE FROM labels WHERE label = ? AND revoked_at IS NOT NULL AND revoked_at < ?`, label, cutoff); err != nil {
		return fmt.Errorf("remove expired label reservation: %w", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM labels WHERE email = ? AND (revoked_at IS NULL OR revoked_at >= ?)`,
		email, cutoff).Scan(&n); err != nil {
		return err
	}
	if n >= emailLabelCap {
		return ErrEmailCap
	}
	now := s.now().Unix()
	var ipLabels int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM labels WHERE ipv4 = ? AND created_at >= ?`, ipv4, now-int64(newLabelsIPWindow.Seconds())).Scan(&ipLabels); err != nil {
		return err
	}
	if ipLabels >= newLabelsPerIP30Days {
		return ErrIPLabelCap
	}
	_, err := s.db.Exec(`INSERT INTO labels(label, ipv4, email, token_hash, created_at, last_seen)
		VALUES(?,?,?,?,?,?)`, label, ipv4, email, tokenHash, now, now)
	if err != nil {
		return err
	}
	s.Audit(email, "label.create", label+" "+ipv4)
	return nil
}

// DeleteLabel hard-deletes a label row. This is the ROLLBACK path for a claim
// that reserved the row and then failed to publish DNS — nothing was ever
// handed to the caller, so the name must become available again.
//
// RevokeLabel is deliberately NOT a substitute: a revoked name is burned by
// design (never reissued), so using it here would leak one of the 26 collision
// suffixes for that source IP on every transient DNS outage, and would still
// count against the claimer's per-email cap. Do not use this for anything a
// user has actually been given.
func (s *Store) DeleteLabel(label string) error {
	_, err := s.db.Exec(`DELETE FROM labels WHERE label = ?`, label)
	return err
}

// ReusableLabel returns a label this email already claimed from this IPv4
// that its box never put into use: live, not moved, and no heartbeat or ACME
// call ever arrived on its token. That is a claim whose setup never finished
// (installer re-run, Back through the installer screens, a retried panel
// claim), so the same verified email at the same address gets it back instead
// of a fresh collision suffix — each of which would hold one of the IP's 26
// names and one slot of the per-email cap for good. Oldest first, so every
// retry lands on the same, shortest name. ErrNotFound when there is none.
func (s *Store) ReusableLabel(email, ipv4 string) (string, error) {
	var label string
	err := s.db.QueryRow(`SELECT label FROM labels
		WHERE email = ? AND ipv4 = ? AND revoked_at IS NULL AND moved_at IS NULL
		  AND checked_in_at IS NULL
		ORDER BY created_at, label LIMIT 1`, email, ipv4).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return label, err
}

// ReissueToken replaces the token of a never-checked-in label (see
// ReusableLabel). The old token stops working at once. The WHERE clause
// re-checks the conditions, so a label that checked in after the lookup is
// left alone (ErrNotFound) rather than taken from its box.
func (s *Store) ReissueToken(label, email, tokenHash string) error {
	res, err := s.db.Exec(`UPDATE labels SET token_hash = ?
		WHERE label = ? AND email = ? AND revoked_at IS NULL AND moved_at IS NULL
		  AND checked_in_at IS NULL`, tokenHash, label, email)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.Audit(email, "label.reissue", label)
	return nil
}

// LabelExists reports whether a label row exists. Revoked names remain reserved
// until labelReissueHold has elapsed.
func (s *Store) LabelExists(label string) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM labels WHERE label = ? AND
		(revoked_at IS NULL OR revoked_at >= ?)`, label, s.now().Add(-labelReissueHold).Unix()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LabelByToken resolves the caller's label from its bearer token. THE
// security pivot of the whole API: handlers never accept a label parameter —
// the token IS the identity, so a valid token can only ever act on its own
// label (blueprint invariant 1).
func (s *Store) LabelByToken(rawToken string) (*Label, error) {
	var l Label
	var created, seen int64
	var revoked sql.NullInt64
	err := s.db.QueryRow(`SELECT label, ipv4, email, created_at, last_seen, revoked_at
		FROM labels WHERE token_hash = ?`, hashToken(rawToken)).
		Scan(&l.Label, &l.IPv4, &l.Email, &created, &seen, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if revoked.Valid {
		return nil, ErrLabelRevoked
	}
	l.CreatedAt = time.Unix(created, 0)
	l.LastSeen = time.Unix(seen, 0)
	return &l, nil
}

// TouchLabel updates last_seen (heartbeat, ACME present) and stamps
// checked_in_at the first time: from then on the label is in use and claim
// never reissues it.
func (s *Store) TouchLabel(label string) error {
	now := s.now().Unix()
	_, err := s.db.Exec(`UPDATE labels SET last_seen = ?, checked_in_at = COALESCE(checked_in_at, ?)
		WHERE label = ?`, now, now, label)
	return err
}

// RevokeLabel marks a label revoked (abuse desk / release).
func (s *Store) RevokeLabel(label, actor string) error {
	res, err := s.db.Exec(`UPDATE labels SET revoked_at = ? WHERE label = ? AND revoked_at IS NULL`,
		s.now().Unix(), label)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.Audit(actor, "label.revoke", label)
	return nil
}

// MarkMoved stamps moved_at the first time a heartbeat sees the box's source
// IP stop matching its label. Idempotent by design: only the first detection
// sets the clock (WHERE moved_at IS NULL), so a box that keeps heartbeating
// the old token through a move does NOT reset the reclaim window every tick.
// Revoked rows are skipped — a burned label has no clock to start.
func (s *Store) MarkMoved(label string) error {
	_, err := s.db.Exec(`UPDATE labels SET moved_at = ?
		WHERE label = ? AND moved_at IS NULL AND revoked_at IS NULL`,
		s.now().Unix(), label)
	return err
}

// ClearMoved unstamps moved_at when the box's source IP matches its label
// again. A transient egress change (flapping NAT, a brief re-IP that reverts)
// must never lead to a reclaim, so any pending clock is cancelled the moment
// the box is seen at its own address.
func (s *Store) ClearMoved(label string) error {
	_, err := s.db.Exec(`UPDATE labels SET moved_at = NULL
		WHERE label = ? AND moved_at IS NOT NULL`, label)
	return err
}

// MovedLabelsBefore returns the labels whose source IP stopped matching at or
// before cutoff and are still live (not revoked) — the reaper's worklist,
// oldest move first.
func (s *Store) MovedLabelsBefore(cutoff time.Time) ([]string, error) {
	rows, err := s.db.Query(`SELECT label FROM labels
		WHERE moved_at IS NOT NULL AND moved_at <= ? AND revoked_at IS NULL
		ORDER BY moved_at`, cutoff.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ReclaimLabel revokes a moved-out label on the reaper's behalf. Same effect
// as RevokeLabel — the name is burned, never reissued — but audited as
// "label.reclaim" so the abuse desk can tell an automatic move-reclaim apart
// from a punitive revoke.
func (s *Store) ReclaimLabel(label string) error {
	res, err := s.db.Exec(`UPDATE labels SET revoked_at = ? WHERE label = ? AND revoked_at IS NULL`,
		s.now().Unix(), label)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.Audit("reaper", "label.reclaim", label)
	return nil
}

// Audit best-effort appends an audit row; the service never fails an
// operation because the audit insert did.
func (s *Store) Audit(actor, action, detail string) {
	_, _ = s.db.Exec(`INSERT INTO audit(at, actor, action, detail) VALUES(?,?,?,?)`,
		s.now().Unix(), actor, action, detail)
}
