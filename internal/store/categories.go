package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Categories group the images of one box (Sources or Styles). They live in
// a hidden file inside the box, so backups carry them and a box listing
// never shows it. Each image is in at most one category; an image with no
// entry is uncategorized.
type Categories struct {
	// List holds every category, also empty ones, in the order made.
	List []string `json:"list"`
	// Files maps an image file name to its category.
	Files map[string]string `json:"files"`
}

// CategoriesFile is the hidden file in each box.
const CategoriesFile = ".categories.json"

// MaxCategoryLen caps a category name (in characters).
const MaxCategoryLen = 40

var catMu sync.Mutex

var (
	ErrCategoryName   = errors.New("category name must be 1 to 40 characters")
	ErrCategoryExists = errors.New("a category with that name already exists")
	ErrNoCategory     = errors.New("no such category")
)

// CleanCategory trims a category name and checks it.
func CleanCategory(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len([]rune(name)) > MaxCategoryLen {
		return "", ErrCategoryName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrCategoryName
		}
	}
	return name, nil
}

// LoadCategories reads the categories of dir. A missing or broken file
// gives empty categories. Entries for images that no longer exist are kept
// out of the result.
func LoadCategories(dir string) Categories {
	catMu.Lock()
	defer catMu.Unlock()
	return loadCats(dir)
}

func loadCats(dir string) Categories {
	c := Categories{List: []string{}, Files: map[string]string{}}
	raw, err := os.ReadFile(filepath.Join(dir, CategoriesFile))
	if err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	if c.List == nil {
		c.List = []string{}
	}
	if c.Files == nil {
		c.Files = map[string]string{}
	}
	// Every assigned category is in the list (a hand-edited file may miss one).
	known := map[string]bool{}
	for _, n := range c.List {
		known[n] = true
	}
	extra := []string{}
	for _, cat := range c.Files {
		if cat != "" && !known[cat] {
			known[cat] = true
			extra = append(extra, cat)
		}
	}
	sort.Strings(extra)
	c.List = append(c.List, extra...)
	return c
}

func saveCats(dir string, c Categories) error {
	for name, cat := range c.Files {
		if cat == "" {
			delete(c.Files, name)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			delete(c.Files, name) // the image is gone
		}
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dir, CategoriesFile), raw, 0o644)
}

func updateCats(dir string, fn func(c *Categories) error) (Categories, error) {
	catMu.Lock()
	defer catMu.Unlock()
	c := loadCats(dir)
	if err := fn(&c); err != nil {
		return c, err
	}
	return c, saveCats(dir, c)
}

func (c *Categories) has(name string) bool {
	for _, n := range c.List {
		if n == name {
			return true
		}
	}
	return false
}

// AddCategory makes a new, empty category.
func AddCategory(dir, name string) (Categories, error) {
	name, err := CleanCategory(name)
	if err != nil {
		return Categories{}, err
	}
	return updateCats(dir, func(c *Categories) error {
		if c.has(name) {
			return ErrCategoryExists
		}
		c.List = append(c.List, name)
		return nil
	})
}

// RenameCategory renames a category; its images move with it.
func RenameCategory(dir, oldName, newName string) (Categories, error) {
	newName, err := CleanCategory(newName)
	if err != nil {
		return Categories{}, err
	}
	return updateCats(dir, func(c *Categories) error {
		if !c.has(oldName) {
			return ErrNoCategory
		}
		if newName == oldName {
			return nil
		}
		if c.has(newName) {
			return ErrCategoryExists
		}
		for i, n := range c.List {
			if n == oldName {
				c.List[i] = newName
			}
		}
		for f, cat := range c.Files {
			if cat == oldName {
				c.Files[f] = newName
			}
		}
		return nil
	})
}

// DeleteCategory removes a category. Its images stay, uncategorized.
func DeleteCategory(dir, name string) (Categories, error) {
	return updateCats(dir, func(c *Categories) error {
		if !c.has(name) {
			return ErrNoCategory
		}
		out := c.List[:0]
		for _, n := range c.List {
			if n != name {
				out = append(out, n)
			}
		}
		c.List = out
		for f, cat := range c.Files {
			if cat == name {
				delete(c.Files, f)
			}
		}
		return nil
	})
}

// AssignCategory puts images into a category ("" makes them uncategorized).
// A category that does not exist yet is made.
func AssignCategory(dir string, names []string, cat string) (Categories, error) {
	if cat != "" {
		var err error
		if cat, err = CleanCategory(cat); err != nil {
			return Categories{}, err
		}
	}
	for _, n := range names {
		if _, err := SafeFileIn(dir, n); err != nil {
			return Categories{}, err
		}
	}
	return updateCats(dir, func(c *Categories) error {
		if cat != "" && !c.has(cat) {
			c.List = append(c.List, cat)
		}
		for _, n := range names {
			if cat == "" {
				delete(c.Files, n)
			} else {
				c.Files[n] = cat
			}
		}
		return nil
	})
}

// forgetCategory drops a deleted image from the categories file.
func forgetCategory(dir, name string) {
	catMu.Lock()
	defer catMu.Unlock()
	c := loadCats(dir)
	if _, ok := c.Files[name]; !ok {
		return
	}
	delete(c.Files, name)
	_ = saveCats(dir, c)
}

// CategoryFilter returns a test for image file names: true when the image
// is in one of cats. "" in cats stands for uncategorized images. Empty cats
// means every image.
func CategoryFilter(dir string, cats []string) func(name string) bool {
	if len(cats) == 0 {
		return func(string) bool { return true }
	}
	c := LoadCategories(dir)
	want := map[string]bool{}
	for _, n := range cats {
		want[n] = true
	}
	return func(name string) bool { return want[c.Files[name]] }
}
