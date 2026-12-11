package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "sources", "a.png"), "A")
	write(t, filepath.Join(src, "styles", "b.jpg"), "B")
	write(t, filepath.Join(src, "picked", "r1__001_a__b__01.png"), "P")
	write(t, filepath.Join(src, "runs", "r1", "001_a__b", "description.txt"), "a cat in ink")
	write(t, filepath.Join(src, "runs", "r1", "001_a__b", "01.png"), "IMG")
	write(t, filepath.Join(src, "auth.json"), `{"username":"admin"}`)
	write(t, filepath.Join(src, "settings.json"), `{"providers":[{"id":"p1","kind":"openai","api_key":"sk-secret"}],"ssh_key":"KEY"}`)

	var buf bytes.Buffer
	m, err := Export(&buf, src, ExportOptions{Version: "test", Settings: true, Keys: false})
	if err != nil {
		t.Fatal(err)
	}
	if m.Files != 5 {
		t.Fatalf("files = %d", m.Files)
	}
	zr, _ := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	for _, f := range zr.File {
		if f.Name == "auth.json" {
			t.Fatal("login must not be exported")
		}
		if f.Name == "settings.json" {
			rc, _ := f.Open()
			var b bytes.Buffer
			b.ReadFrom(rc)
			if strings.Contains(b.String(), "sk-secret") || strings.Contains(b.String(), "KEY") {
				t.Fatal("keys leaked with Keys=false")
			}
		}
	}

	dst := t.TempDir()
	write(t, filepath.Join(dst, "settings.json"), `{"providers":[{"id":"p1","kind":"openai","api_key":"sk-local"}]}`)
	zp := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(zp, buf.Bytes(), 0o600)
	res, err := Import(zp, dst, ImportOptions{Settings: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 5 || res.Runs != 1 || !res.Settings {
		t.Fatalf("result %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "runs", "r1", "001_a__b", "description.txt")); string(b) != "a cat in ink" {
		t.Fatal("description not restored")
	}
	var set struct {
		Providers []struct {
			APIKey string `json:"api_key"`
		} `json:"providers"`
	}
	raw, _ := os.ReadFile(filepath.Join(dst, "settings.json"))
	json.Unmarshal(raw, &set)
	if set.Providers[0].APIKey != "sk-local" {
		t.Fatalf("local key not kept: %s", raw)
	}
	// Running it again adds nothing.
	res, err = Import(zp, dst, ImportOptions{})
	if err != nil || res.Added != 0 || res.Skipped != 5 {
		t.Fatalf("second import %+v %v", res, err)
	}
}

func TestRejectsUnsafePaths(t *testing.T) {
	for _, n := range []string{"../x", "runs/../../etc/passwd", "/etc/passwd", "auth.json", "runs", `runs\x`, "tls/self.key"} {
		if _, ok := safeRel(n); ok {
			t.Errorf("%q accepted", n)
		}
	}
	if _, ok := safeRel("runs/r1/001/01.png"); !ok {
		t.Error("normal path refused")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("manifest.json")
	w.Write([]byte(`{"app":"blendartai","format":1}`))
	w, _ = zw.Create("runs/../../evil.txt")
	w.Write([]byte("x"))
	zw.Close()
	zp := filepath.Join(t.TempDir(), "evil.zip")
	os.WriteFile(zp, buf.Bytes(), 0o600)
	if _, err := Import(zp, t.TempDir(), ImportOptions{}); err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestNotABackup(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("runs/r/x.txt")
	w.Write([]byte("x"))
	zw.Close()
	zp := filepath.Join(t.TempDir(), "x.zip")
	os.WriteFile(zp, buf.Bytes(), 0o600)
	if _, err := Import(zp, t.TempDir(), ImportOptions{}); err == nil {
		t.Fatal("zip without manifest accepted")
	}
}

func TestSameImageStoredOnce(t *testing.T) {
	src := t.TempDir()
	img := strings.Repeat("pixel", 1000)
	write(t, filepath.Join(src, "runs", "r1", "001_a__b", "01.png"), img)
	write(t, filepath.Join(src, "runs", "r1", "001_a__b", "01.json"), `{"seed":1}`)
	write(t, filepath.Join(src, "picked", "r1__001_a__b__01.png"), img)
	write(t, filepath.Join(src, "picked", "r1__001_a__b__01.json"), `{"seed":1}`)

	var buf bytes.Buffer
	m, err := Export(&buf, src, ExportOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Files != 2 || len(m.Copies) != 2 || m.SavedBytes != int64(len(img))+10 {
		t.Fatalf("manifest %+v", m)
	}
	zr, _ := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	pngs := 0
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".png") {
			pngs++
		}
	}
	if pngs != 1 {
		t.Fatalf("image stored %d times", pngs)
	}

	dst := t.TempDir()
	zp := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(zp, buf.Bytes(), 0o600)
	res, err := Import(zp, dst, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 4 {
		t.Fatalf("result %+v", res)
	}
	for _, p := range []string{"runs/r1/001_a__b/01.png", "picked/r1__001_a__b__01.png"} {
		if b, _ := os.ReadFile(filepath.Join(dst, filepath.FromSlash(p))); string(b) != img {
			t.Fatalf("%s not restored", p)
		}
	}
	res, _ = Import(zp, dst, ImportOptions{})
	if res.Added != 0 || res.Skipped != 4 {
		t.Fatalf("second import %+v", res)
	}
}
