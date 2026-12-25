package profiles

import (
	"air-traffic-control/backend/pkg/drift"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	_ "modernc.org/sqlite"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const StatusCompliant, StatusDrifted, StatusUnknown = "compliant", "drifted", "unknown"
const profileCols = `id, name, description, packages, services, mounts, sysctls, createdAt, updatedAt`

var (
	ErrValidation                               = errors.New("validation error")
	ErrNotFound                                 = errors.New("host profile not found")
	ErrConflict                                 = errors.New("host profile conflict")
	namePattern, packagePattern, servicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$`)
	hostIDPattern, fstypePattern, sysctlPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	ctrlPattern                                 = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

const schemaSQL = `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON; CREATE TABLE IF NOT EXISTS host_profiles (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, description TEXT NOT NULL DEFAULT '', packages TEXT NOT NULL DEFAULT '{}', services TEXT NOT NULL DEFAULT '{}', mounts TEXT NOT NULL DEFAULT '[]', sysctls TEXT NOT NULL DEFAULT '{}', createdAt INTEGER NOT NULL, updatedAt INTEGER NOT NULL); CREATE TABLE IF NOT EXISTS host_profile_assignments (profileID TEXT NOT NULL, hostID TEXT NOT NULL, assignedAt INTEGER NOT NULL, PRIMARY KEY (profileID, hostID), FOREIGN KEY (profileID) REFERENCES host_profiles(id) ON DELETE CASCADE); CREATE INDEX IF NOT EXISTS idx_host_profile_assignments_host ON host_profile_assignments(hostID);`

func bad(msg string) error  { return fmt.Errorf("%w: %s", ErrValidation, msg) }
func dupErr(err error) bool { return err != nil && strings.Contains(err.Error(), "UNIQUE") }

type Profile struct {
	ID          string                       `json:"id"`
	Name        string                       `json:"name"`
	Description string                       `json:"description"`
	Packages    map[string]string            `json:"packages"`
	Services    map[string]drift.ServiceRule `json:"services"`
	Mounts      []drift.MountRule            `json:"mounts"`
	Sysctls     map[string]string            `json:"sysctls"`
	CreatedAt   time.Time                    `json:"createdAt"`
	UpdatedAt   time.Time                    `json:"updatedAt"`
}
type Assignment struct {
	ProfileID  string    `json:"profileId"`
	HostID     string    `json:"hostId"`
	AssignedAt time.Time `json:"assignedAt"`
}
type Store struct {
	db  *sql.DB
	now func() time.Time
}

func OpenStore(dbPath string, now func() time.Time) (*Store, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, bad("database path is required")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
		_ = os.Chmod(dbPath, 0o600)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}, nil
}
func (s *Store) Close() error { return s.db.Close() }
func normalize(in Profile) (Profile, error) {
	in.Mounts, in.Sysctls = append([]drift.MountRule(nil), in.Mounts...), maps.Clone(in.Sysctls)
	in.Name, in.Description = strings.TrimSpace(in.Name), strings.TrimSpace(in.Description)
	if !namePattern.MatchString(in.Name) || utf8.RuneCountInString(in.Description) > 1024 || ctrlPattern.MatchString(in.Description) {
		return Profile{}, bad("invalid profile name or description")
	}
	for k, v := range in.Packages {
		if !packagePattern.MatchString(k) || (v != "present" && v != "absent") {
			return Profile{}, bad("invalid package rule")
		}
	}
	for k, r := range in.Services {
		if !servicePattern.MatchString(k) || (r.State != "active" && r.State != "inactive") {
			return Profile{}, bad("invalid service rule")
		}
	}
	for i := range in.Mounts {
		m := &in.Mounts[i]
		m.Target, m.FSType = strings.TrimSpace(m.Target), strings.ToLower(strings.TrimSpace(m.FSType))
		if !strings.HasPrefix(m.Target, "/") || utf8.RuneCountInString(m.Target) > 4096 || ctrlPattern.MatchString(m.Target) || strings.Contains("/"+m.Target+"/", "/../") || (m.FSType != "" && !fstypePattern.MatchString(m.FSType)) {
			return Profile{}, bad("invalid mount rule")
		}
		m.Target = path.Clean(m.Target)
	}
	for k, v := range in.Sysctls {
		v = strings.TrimSpace(v)
		if !sysctlPattern.MatchString(k) || v == "" || utf8.RuneCountInString(v) > 128 || ctrlPattern.MatchString(v) {
			return Profile{}, bad("invalid sysctl rule")
		}
		in.Sysctls[k] = v
	}
	return in, nil
}
func mustJSON(v any, empty string) string {
	b, _ := json.Marshal(v)
	if string(b) == "null" {
		return empty
	}
	return string(b)
}
func scanProfile(row interface{ Scan(...any) error }) (Profile, error) {
	var p Profile
	var pk, sv, mt, sy string
	var c, u int64
	err := row.Scan(&p.ID, &p.Name, &p.Description, &pk, &sv, &mt, &sy, &c, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	for _, part := range [][2]any{{pk, &p.Packages}, {sv, &p.Services}, {mt, &p.Mounts}, {sy, &p.Sysctls}} {
		if err := json.Unmarshal([]byte(part[0].(string)), part[1]); err != nil {
			return Profile{}, err
		}
	}
	p.CreatedAt, p.UpdatedAt = time.Unix(0, c).UTC(), time.Unix(0, u).UTC()
	return p, nil
}
func (s *Store) save(ctx context.Context, upd bool, id string, in Profile) (Profile, error) {
	p, err := normalize(in)
	if err != nil {
		return Profile{}, err
	}
	now := s.now().UTC()
	if !upd {
		var raw [16]byte
		_, _ = rand.Read(raw[:])
		id, p.CreatedAt = "prof_"+hex.EncodeToString(raw[:]), now
	}
	p.ID, p.UpdatedAt = id, now
	pk, sv, mt, sy := mustJSON(p.Packages, "{}"), mustJSON(p.Services, "{}"), mustJSON(p.Mounts, "[]"), mustJSON(p.Sysctls, "{}")
	_, err = s.db.ExecContext(ctx, `INSERT INTO host_profiles (`+profileCols+`) VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name, description=excluded.description, packages=excluded.packages, services=excluded.services, mounts=excluded.mounts, sysctls=excluded.sysctls, updatedAt=excluded.updatedAt`,
		p.ID, p.Name, p.Description, pk, sv, mt, sy, p.CreatedAt.UnixNano(), p.UpdatedAt.UnixNano())
	if err != nil {
		if dupErr(err) {
			return Profile{}, ErrConflict
		}
		return Profile{}, err
	}
	return s.Get(ctx, id)
}
func (s *Store) Create(ctx context.Context, in Profile) (Profile, error) {
	return s.save(ctx, false, "", in)
}
func (s *Store) Update(ctx context.Context, id string, in Profile) (Profile, error) {
	id = strings.TrimSpace(id)
	if _, err := s.Get(ctx, id); err != nil {
		return Profile{}, err
	}
	return s.save(ctx, true, id, in)
}
func (s *Store) Get(ctx context.Context, id string) (Profile, error) {
	return scanProfile(s.db.QueryRowContext(ctx, `SELECT `+profileCols+` FROM host_profiles WHERE id=?`, strings.TrimSpace(id)))
}
func (s *Store) List(ctx context.Context) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+profileCols+` FROM host_profiles ORDER BY name COLLATE NOCASE ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Profile{}
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM host_profiles WHERE id=?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) AssignHost(ctx context.Context, profileID, hostID string) (Assignment, error) {
	profileID, hostID = strings.TrimSpace(profileID), strings.TrimSpace(hostID)
	if !hostIDPattern.MatchString(hostID) {
		return Assignment{}, bad("invalid host ID")
	}
	now := s.now().UTC()
	res, err := s.db.ExecContext(ctx, `INSERT INTO host_profile_assignments (profileID, hostID, assignedAt) SELECT ?,?,? WHERE EXISTS (SELECT 1 FROM host_profiles WHERE id=?)`,
		profileID, hostID, now.UnixNano(), profileID)
	if err != nil {
		if dupErr(err) {
			return Assignment{}, ErrConflict
		}
		return Assignment{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Assignment{}, ErrNotFound
	}
	return Assignment{ProfileID: profileID, HostID: hostID, AssignedAt: now}, nil
}
func (s *Store) UnassignHost(ctx context.Context, profileID, hostID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM host_profile_assignments WHERE profileID=? AND hostID=?`, strings.TrimSpace(profileID), strings.TrimSpace(hostID))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) ListAssignments(ctx context.Context) ([]Assignment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT profileID, hostID, assignedAt FROM host_profile_assignments ORDER BY profileID ASC, hostID ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Assignment{}
	for rows.Next() {
		var a Assignment
		var ts int64
		if err := rows.Scan(&a.ProfileID, &a.HostID, &ts); err != nil {
			return nil, err
		}
		a.AssignedAt = time.Unix(0, ts).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}
