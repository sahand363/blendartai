package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCategories(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.png", "b.png", "c.png"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := AddCategory(dir, "  Faces "); err != nil {
		t.Fatal(err)
	}
	if _, err := AddCategory(dir, "Faces"); err != ErrCategoryExists {
		t.Fatalf("want exists, got %v", err)
	}
	if _, err := AssignCategory(dir, []string{"a.png", "b.png"}, "Faces"); err != nil {
		t.Fatal(err)
	}
	if _, err := AssignCategory(dir, []string{"../x.png"}, "Faces"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if _, err := AssignCategory(dir, []string{"c.png"}, "Animals"); err != nil {
		t.Fatal(err)
	}
	keep := CategoryFilter(dir, []string{"Faces"})
	if !keep("a.png") || !keep("b.png") || keep("c.png") {
		t.Fatal("filter Faces wrong")
	}
	if _, err := RenameCategory(dir, "Faces", "People"); err != nil {
		t.Fatal(err)
	}
	if c := LoadCategories(dir); c.Files["a.png"] != "People" {
		t.Fatalf("rename did not move images: %+v", c)
	}
	if err := DeleteImage(dir, "a.png"); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadCategories(dir).Files["a.png"]; ok {
		t.Fatal("deleted image still listed")
	}
	if _, err := DeleteCategory(dir, "People"); err != nil {
		t.Fatal(err)
	}
	none := CategoryFilter(dir, []string{""})
	if !none("b.png") || none("c.png") {
		t.Fatal("uncategorized filter wrong")
	}
	if all := CategoryFilter(dir, nil); !all("c.png") {
		t.Fatal("empty filter should keep all")
	}
	files, _ := ListImages(dir)
	for _, f := range files {
		if f.Name == CategoriesFile {
			t.Fatal("categories file listed as an image")
		}
	}
}
