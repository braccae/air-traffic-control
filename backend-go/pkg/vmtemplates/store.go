package vmtemplates

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	HypervisorLibvirt, HypervisorProxmox                             = "libvirt", "proxmox"
	MinVCPUs, MaxVCPUs, MinRAMMiB, MaxRAMMiB, MinDiskGiB, MaxDiskGiB = 1, 128, 256, 1048576, 1, 16384
)

var (
	ErrValidation = errors.New("vmtemplates: validation error")
	ErrNotFound   = errors.New("vmtemplates: template not found")
	ErrConflict   = errors.New("vmtemplates: template conflict")
	usernameRe    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	osFamilyRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	imageRefRe    = regexp.MustCompile(`^[A-Za-z0-9._:/@+%=][A-Za-z0-9._:/@+%=-]{0,511}$`)
	sha256Re      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hostnameRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	packageRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,127}$`)
)

type validationError struct{ msg string }

func (e validationError) Error() string { return e.msg }
func (e validationError) Unwrap() error { return ErrValidation }
func invalid(f string, a ...any) error  { return validationError{msg: fmt.Sprintf(f, a...)} }

type Template struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	OSFamily       string    `json:"osFamily"`
	Hypervisor     string    `json:"hypervisor"`
	ImageRef       string    `json:"imageRef"`
	SHA256         string    `json:"sha256,omitempty"`
	DefaultVCPUs   int       `json:"defaultVCPUs"`
	DefaultRAMMiB  int       `json:"defaultRAMMiB"`
	DefaultDiskGiB int       `json:"defaultDiskGiB"`
	DefaultUser    string    `json:"defaultUser"`
	Tags           []string  `json:"tags"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}
type TemplateInput = Template
type StoreOptions struct{ Now func() time.Time }
type Store struct {
	db  *sql.DB
	now func() time.Time
}

const templateCols = `id, name, os_family, hypervisor, image_ref, sha256, default_vcpus, default_ram_mib, default_disk_gib, default_user, tags, created_at, updated_at`
const schemaSQL = `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS vm_templates (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, os_family TEXT NOT NULL, hypervisor TEXT NOT NULL CHECK (hypervisor IN ('libvirt','proxmox')), image_ref TEXT NOT NULL, sha256 TEXT NOT NULL DEFAULT '', default_vcpus INTEGER NOT NULL, default_ram_mib INTEGER NOT NULL, default_disk_gib INTEGER NOT NULL, default_user TEXT NOT NULL, tags TEXT NOT NULL DEFAULT '[]', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);`

func OpenStore(dbPath string, opts StoreOptions) (*Store, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, invalid("database path is required")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		_ = os.MkdirAll(filepath.Dir(dbPath), 0o700)
		f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
		if err := os.Chmod(dbPath, 0o600); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{db: db, now: opts.Now}, nil
}
func (s *Store) Close() error { return s.db.Close() }
func ValidateTemplateInput(in TemplateInput) (TemplateInput, error) {
	in.Name, in.OSFamily, in.Hypervisor = strings.TrimSpace(in.Name), strings.TrimSpace(in.OSFamily), strings.ToLower(strings.TrimSpace(in.Hypervisor))
	in.ImageRef, in.SHA256, in.DefaultUser = strings.TrimSpace(in.ImageRef), strings.ToLower(strings.TrimSpace(in.SHA256)), strings.TrimSpace(in.DefaultUser)
	if hasControlChar(in.Name) || in.Name == "" || utf8.RuneCountInString(in.Name) > 128 || !osFamilyRe.MatchString(in.OSFamily) || (in.Hypervisor != HypervisorLibvirt && in.Hypervisor != HypervisorProxmox) || !imageRefRe.MatchString(in.ImageRef) || (in.SHA256 != "" && !sha256Re.MatchString(in.SHA256)) || !usernameRe.MatchString(in.DefaultUser) || in.DefaultVCPUs < MinVCPUs || in.DefaultVCPUs > MaxVCPUs || in.DefaultRAMMiB < MinRAMMiB || in.DefaultRAMMiB > MaxRAMMiB || in.DefaultDiskGiB < MinDiskGiB || in.DefaultDiskGiB > MaxDiskGiB {
		return TemplateInput{}, invalid("template fields are invalid or out of range")
	}
	tags := make([]string, 0, len(in.Tags))
	for _, raw := range in.Tags {
		if tag := strings.TrimSpace(raw); tag != "" {
			tags = append(tags, tag)
		}
	}
	in.Tags = tags
	return in, nil
}
func hasControlChar(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 }
func (s *Store) Create(ctx context.Context, in TemplateInput) (Template, error) {
	norm, err := ValidateTemplateInput(in)
	if err != nil {
		return Template{}, err
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	now := s.now().UTC()
	norm.ID, norm.CreatedAt, norm.UpdatedAt = "vmt_"+hex.EncodeToString(raw[:]), now, now
	tagsJSON, _ := json.Marshal(norm.Tags)
	_, err = s.db.ExecContext(ctx, `INSERT INTO vm_templates (`+templateCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		norm.ID, norm.Name, norm.OSFamily, norm.Hypervisor, norm.ImageRef, norm.SHA256, norm.DefaultVCPUs, norm.DefaultRAMMiB, norm.DefaultDiskGiB, norm.DefaultUser, string(tagsJSON), norm.CreatedAt.UnixNano(), norm.UpdatedAt.UnixNano())
	if err != nil {
		if isUniqueErr(err) {
			return Template{}, ErrConflict
		}
		return Template{}, err
	}
	return norm, nil
}
func (s *Store) Get(ctx context.Context, id string) (Template, error) {
	return scanTemplate(s.db.QueryRowContext(ctx, `SELECT `+templateCols+` FROM vm_templates WHERE id=?`, strings.TrimSpace(id)))
}
func (s *Store) List(ctx context.Context) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+templateCols+` FROM vm_templates ORDER BY name COLLATE NOCASE ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func (s *Store) Update(ctx context.Context, id string, in TemplateInput) (Template, error) {
	norm, err := ValidateTemplateInput(in)
	if err != nil {
		return Template{}, err
	}
	tagsJSON, _ := json.Marshal(norm.Tags)
	row := s.db.QueryRowContext(ctx, `UPDATE vm_templates SET name=?, os_family=?, hypervisor=?, image_ref=?, sha256=?, default_vcpus=?, default_ram_mib=?, default_disk_gib=?, default_user=?, tags=?, updated_at=? WHERE id=? RETURNING `+templateCols,
		norm.Name, norm.OSFamily, norm.Hypervisor, norm.ImageRef, norm.SHA256, norm.DefaultVCPUs, norm.DefaultRAMMiB, norm.DefaultDiskGiB, norm.DefaultUser, string(tagsJSON), s.now().UTC().UnixNano(), strings.TrimSpace(id))
	t, err := scanTemplate(row)
	if err != nil {
		if isUniqueErr(err) {
			return Template{}, ErrConflict
		}
		return Template{}, err
	}
	return t, nil
}
func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM vm_templates WHERE id=?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
func scanTemplate(row interface{ Scan(...any) error }) (Template, error) {
	var t Template
	var tagsRaw string
	var created, updated int64
	err := row.Scan(&t.ID, &t.Name, &t.OSFamily, &t.Hypervisor, &t.ImageRef, &t.SHA256, &t.DefaultVCPUs, &t.DefaultRAMMiB, &t.DefaultDiskGiB, &t.DefaultUser, &tagsRaw, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, err
	}
	if err := json.Unmarshal([]byte(tagsRaw), &t.Tags); err != nil {
		return Template{}, err
	}
	t.CreatedAt, t.UpdatedAt = time.Unix(0, created).UTC(), time.Unix(0, updated).UTC()
	return t, nil
}
func isUniqueErr(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}
