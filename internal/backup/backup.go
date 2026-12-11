// Package backup exports everything Blendartai made (runs with their images
// and descriptions, picked images, sources, styles and, optionally, the
// settings) into one zip file, and imports such a file on another server.
//
// The zip holds the data folder as it is on disk, plus manifest.json:
//
//	manifest.json
//	settings.json          (only when settings are included)
//	sources/…  styles/…  picked/…  runs/<run>/…
//
// Every file is stored once. A file whose bytes equal one already in the zip
// (a picked image is a copy of its run image) is listed in manifest.copies
// instead, and import recreates it from the stored one.
//
// The login (auth.json), the setup code and TLS certificates are never
// exported: the new server keeps its own.
package backup

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Format is bumped when the layout changes in a way old readers can't load.
const Format = 2

// Dirs are the folders of the data dir that go into a backup.
var Dirs = []string{"sources", "styles", "picked", "runs"}

// Manifest describes a backup.
type Manifest struct {
	App       string    `json:"app"`
	Format    int       `json:"format"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	Settings  bool      `json:"settings"`
	Keys      bool      `json:"keys"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	// Copies maps a file to the stored file with the same bytes.
	Copies map[string]string `json:"copies,omitempty"`
	// SavedBytes is what Copies kept out of the zip.
	SavedBytes int64 `json:"saved_bytes,omitempty"`
}

// ExportOptions picks what goes into the zip.
type ExportOptions struct {
	Version  string
	Settings bool // include settings.json (providers, prompts, limits)
	Keys     bool // keep API keys inside settings.json (else they are blanked)
	// Runs limits the export to these run IDs; empty means every run.
	Runs []string
}

// Export writes a zip of dataDir to w and returns its manifest.
func Export(w io.Writer, dataDir string, opt ExportOptions) (Manifest, error) {
	m := Manifest{App: "blendartai", Format: Format, Version: opt.Version, CreatedAt: time.Now().UTC(), Settings: opt.Settings, Keys: opt.Settings && opt.Keys}
	zw := zip.NewWriter(w)
	seen := map[string]string{} // sha256+size -> first stored name
	onlyRuns := map[string]bool{}
	for _, r := range opt.Runs {
		onlyRuns[r] = true
	}
	for _, d := range Dirs {
		root := filepath.Join(dataDir, d)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dataDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if e.IsDir() {
				if d == "runs" && len(onlyRuns) > 0 {
					parts := strings.Split(rel, "/")
					if len(parts) == 2 && !onlyRuns[parts[1]] {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".tmp-") {
				return nil
			}
			sum, size, err := hashFile(p)
			if err != nil {
				return err
			}
			if orig, ok := seen[sum]; ok {
				if m.Copies == nil {
					m.Copies = map[string]string{}
				}
				m.Copies[rel] = orig
				m.SavedBytes += size
				return nil
			}
			n, err := addFile(zw, rel, p, compressible(e.Name()))
			if err != nil {
				return err
			}
			seen[sum] = rel
			m.Files++
			m.Bytes += n
			return nil
		})
		if err != nil {
			return m, err
		}
	}
	if opt.Settings {
		raw, err := os.ReadFile(filepath.Join(dataDir, "settings.json"))
		if err == nil {
			if !opt.Keys {
				raw, err = stripKeys(raw)
				if err != nil {
					return m, err
				}
			}
			if err := addBytes(zw, "settings.json", raw); err != nil {
				return m, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return m, err
		}
	}
	mraw, _ := json.MarshalIndent(m, "", "  ")
	if err := addBytes(zw, "manifest.json", mraw); err != nil {
		return m, err
	}
	return m, zw.Close()
}

func compressible(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".zip":
		return false // already compressed
	}
	return true
}

func addFile(zw *zip.Writer, name, src string, deflate bool) (int64, error) {
	f, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	h, err := zip.FileInfoHeader(fi)
	if err != nil {
		return 0, err
	}
	h.Name = name
	h.Method = zip.Store
	if deflate {
		h.Method = zip.Deflate
	}
	dst, err := zw.CreateHeader(h)
	if err != nil {
		return 0, err
	}
	return io.Copy(dst, f)
}

// hashFile returns a key for the file's bytes (sha256 and size) and its size.
func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%s:%d", hex.EncodeToString(h.Sum(nil)), n), n, nil
}

func addBytes(zw *zip.Writer, name string, data []byte) error {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate}
	h.Modified = time.Now()
	dst, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = dst.Write(data)
	return err
}

// stripKeys blanks api_key and ssh_key fields in settings.json.
func stripKeys(raw []byte) ([]byte, error) {
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("bad settings.json: %w", err)
	}
	if ps, ok := s["providers"].([]any); ok {
		for _, p := range ps {
			if pm, ok := p.(map[string]any); ok {
				pm["api_key"] = ""
			}
		}
	}
	delete(s, "ssh_key")
	delete(s, "ssh_password")
	delete(s, "relay_token")
	return json.MarshalIndent(s, "", "  ")
}

// ImportOptions says how to bring a backup in.
type ImportOptions struct {
	// Settings replaces settings.json with the one in the backup (when it
	// has one). Providers whose key was not exported keep the key they
	// have on this server when the provider id matches.
	Settings bool
	// Overwrite replaces files that already exist. Off by default: a
	// restore only adds what is missing, so it is safe to run twice.
	Overwrite bool
	// WriteSettings saves the new settings.json (so the caller can go
	// through its validating store). When nil the file is written as is.
	WriteSettings func(raw []byte) error
}

// ImportResult says what a restore did.
type ImportResult struct {
	Manifest Manifest `json:"manifest"`
	Added    int      `json:"added"`
	Replaced int      `json:"replaced"`
	Skipped  int      `json:"skipped"`
	Runs     int      `json:"runs"`
	Settings bool     `json:"settings"`
}

// MaxEntryBytes caps one file inside a backup (a 4K image is well below).
const MaxEntryBytes = 512 << 20

// Import reads the zip at zipPath into dataDir.
func Import(zipPath, dataDir string, opt ImportOptions) (ImportResult, error) {
	var res ImportResult
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return res, fmt.Errorf("not a zip file: %w", err)
	}
	defer zr.Close()

	var settingsFile *zip.File
	found := false
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			found = true
			raw, err := readEntry(f, 1<<20)
			if err != nil {
				return res, err
			}
			if err := json.Unmarshal(raw, &res.Manifest); err != nil {
				return res, errors.New("manifest.json is broken")
			}
		}
	}
	if !found || res.Manifest.App != "blendartai" {
		return res, errors.New("this is not a Blendartai backup (manifest.json missing)")
	}
	if res.Manifest.Format > Format {
		return res, fmt.Errorf("this backup was made by a newer Blendartai (format %d), update this server first", res.Manifest.Format)
	}
	runs := map[string]bool{}
	for _, f := range zr.File {
		name := f.Name
		if name == "manifest.json" || strings.HasSuffix(name, "/") {
			continue
		}
		if name == "settings.json" {
			settingsFile = f
			continue
		}
		rel, ok := safeRel(name)
		if !ok {
			return res, fmt.Errorf("unsafe path in backup: %q", name)
		}
		if !f.Mode().IsRegular() && f.Mode()&fs.ModeType != 0 {
			continue // links and devices are never restored
		}
		if f.UncompressedSize64 > MaxEntryBytes {
			return res, fmt.Errorf("%s is too large", name)
		}
		if parts := strings.Split(rel, "/"); parts[0] == "runs" && len(parts) > 2 {
			runs[parts[1]] = true
		}
		dst := filepath.Join(dataDir, filepath.FromSlash(rel))
		exists := false
		if _, err := os.Stat(dst); err == nil {
			exists = true
			if !opt.Overwrite {
				res.Skipped++
				continue
			}
		}
		if err := extract(f, dst); err != nil {
			return res, fmt.Errorf("%s: %w", name, err)
		}
		if exists {
			res.Replaced++
		} else {
			res.Added++
		}
	}
	// Files stored once in the zip and listed as copies of it.
	copies := make([]string, 0, len(res.Manifest.Copies))
	for name := range res.Manifest.Copies {
		copies = append(copies, name)
	}
	sort.Strings(copies)
	for _, name := range copies {
		rel, ok := safeRel(name)
		orig, ok2 := safeRel(res.Manifest.Copies[name])
		if !ok || !ok2 {
			return res, fmt.Errorf("unsafe path in backup: %q", name)
		}
		if parts := strings.Split(rel, "/"); parts[0] == "runs" && len(parts) > 2 {
			runs[parts[1]] = true
		}
		dst := filepath.Join(dataDir, filepath.FromSlash(rel))
		exists := false
		if _, err := os.Stat(dst); err == nil {
			exists = true
			if !opt.Overwrite {
				res.Skipped++
				continue
			}
		}
		if err := copyLocal(filepath.Join(dataDir, filepath.FromSlash(orig)), dst); err != nil {
			return res, fmt.Errorf("%s: %w", name, err)
		}
		if exists {
			res.Replaced++
		} else {
			res.Added++
		}
	}
	res.Runs = len(runs)
	if opt.Settings && settingsFile != nil {
		raw, err := readEntry(settingsFile, 8<<20)
		if err != nil {
			return res, err
		}
		cur, _ := os.ReadFile(filepath.Join(dataDir, "settings.json"))
		raw, err = keepLocalKeys(raw, cur)
		if err != nil {
			return res, err
		}
		if opt.WriteSettings != nil {
			err = opt.WriteSettings(raw)
		} else {
			err = writeFile(filepath.Join(dataDir, "settings.json"), raw, 0o600)
		}
		if err != nil {
			return res, fmt.Errorf("settings: %w", err)
		}
		res.Settings = true
	}
	return res, nil
}

// copyLocal copies an already restored file to dst (via a temp file).
func copyLocal(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-restore-*")
	if err != nil {
		return err
	}
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// safeRel accepts only paths inside the exported folders.
func safeRel(name string) (string, bool) {
	if strings.Contains(name, "\\") || strings.Contains(name, "\x00") || strings.HasPrefix(name, "/") {
		return "", false
	}
	clean := path.Clean(name)
	if clean != name || clean == "." || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", false
	}
	top := strings.SplitN(clean, "/", 2)[0]
	for _, d := range Dirs {
		if top == d && strings.Contains(clean, "/") {
			for _, seg := range strings.Split(clean, "/") {
				if seg == ".." || seg == "" {
					return "", false
				}
			}
			return clean, true
		}
	}
	return "", false
}

func readEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is too large", f.Name)
	}
	return data, nil
}

func extract(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	n, err := io.Copy(tmp, io.LimitReader(rc, MaxEntryBytes+1))
	if err == nil && n > MaxEntryBytes {
		err = errors.New("file too large")
	}
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		return err
	}
	if !f.Modified.IsZero() {
		_ = os.Chtimes(dst, f.Modified, f.Modified)
	}
	return nil
}

func writeFile(p string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, p)
}

// keepLocalKeys fills blank API keys (and the SSH key) in the incoming
// settings from the settings this server already has, matching providers
// by id, so restoring a key-less backup does not wipe working keys.
func keepLocalKeys(incoming, current []byte) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(incoming, &in); err != nil {
		return nil, fmt.Errorf("settings.json in the backup is broken: %w", err)
	}
	var cur map[string]any
	if len(current) == 0 || json.Unmarshal(current, &cur) != nil {
		return json.MarshalIndent(in, "", "  ")
	}
	keys := map[string]any{}
	if ps, ok := cur["providers"].([]any); ok {
		for _, p := range ps {
			if pm, ok := p.(map[string]any); ok {
				if id, _ := pm["id"].(string); id != "" {
					keys[id] = pm["api_key"]
				}
			}
		}
	}
	if ps, ok := in["providers"].([]any); ok {
		for _, p := range ps {
			if pm, ok := p.(map[string]any); ok {
				if k, _ := pm["api_key"].(string); k == "" {
					if id, _ := pm["id"].(string); keys[id] != nil {
						pm["api_key"] = keys[id]
					}
				}
			}
		}
	}
	for _, k := range []string{"ssh_key", "ssh_password", "relay_token"} {
		if v, _ := in[k].(string); v == "" && cur[k] != nil {
			in[k] = cur[k]
		}
	}
	return json.MarshalIndent(in, "", "  ")
}
