package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/sahand363/blendartai/internal/config"
	"github.com/sahand363/blendartai/internal/store"
)

type categoryView struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// keepFiles keeps the files whose name passes allow.
func keepFiles(files []store.FileInfo, allow func(string) bool) []store.FileInfo {
	out := []store.FileInfo{}
	for _, f := range files {
		if allow(f.Name) {
			out = append(out, f)
		}
	}
	return out
}

// boxView lists a box (Sources or Styles) with each image's category and
// the categories with their counts.
func boxView(dir string) (map[string]any, error) {
	files, err := store.ListImages(dir)
	if err != nil {
		return nil, err
	}
	c := store.LoadCategories(dir)
	counts := map[string]int{}
	none := 0
	for i := range files {
		cat := c.Files[files[i].Name]
		files[i].Category = cat
		if cat == "" {
			none++
		} else {
			counts[cat]++
		}
	}
	cats := make([]categoryView, 0, len(c.List))
	for _, n := range c.List {
		cats = append(cats, categoryView{Name: n, Count: counts[n]})
	}
	return map[string]any{"files": files, "categories": cats, "uncategorized": none}, nil
}

func (s *Server) handleListBox(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := boxView(dir)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// handleCategories adds, renames, deletes categories and moves images into
// one. A rename or delete also updates the run's category choice.
func (s *Server) handleCategories(dir string, styles bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string   `json:"action"` // add, rename, delete, assign
			Name    string   `json:"name"`
			NewName string   `json:"new_name"`
			Files   []string `json:"files"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		var err error
		switch req.Action {
		case "add":
			_, err = store.AddCategory(dir, req.Name)
		case "rename":
			var clean string
			if clean, err = store.CleanCategory(req.NewName); err == nil {
				if _, err = store.RenameCategory(dir, req.Name, clean); err == nil {
					s.updateCatChoice(styles, func(list []string) []string {
						for i, n := range list {
							if n == req.Name {
								list[i] = clean
							}
						}
						return list
					})
				}
			}
		case "delete":
			if _, err = store.DeleteCategory(dir, req.Name); err == nil {
				s.updateCatChoice(styles, func(list []string) []string {
					return slices.DeleteFunc(list, func(n string) bool { return n == req.Name })
				})
			}
		case "assign":
			if len(req.Files) == 0 {
				err = errors.New("select images first")
			} else {
				_, err = store.AssignCategory(dir, req.Files, req.Name)
			}
		default:
			err = errors.New("unknown action")
		}
		if err != nil {
			if errors.Is(err, store.ErrPathTraversal) {
				writeStoreErr(w, err)
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		v, err := boxView(dir)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func (s *Server) updateCatChoice(styles bool, fn func([]string) []string) {
	_, _ = s.settings.Update(func(c *config.Settings) error {
		if styles {
			c.StyleCats = fn(slices.Clone(c.StyleCats))
		} else {
			c.SourceCats = fn(slices.Clone(c.SourceCats))
		}
		return nil
	})
}

// catNote says which categories a run picks from, for the activity log.
func catNote(set config.Settings) string {
	name := func(list []string) string {
		if len(list) == 0 {
			return "all"
		}
		out := make([]string, len(list))
		for i, n := range list {
			if n == "" {
				n = "uncategorized"
			}
			out[i] = n
		}
		return strings.Join(out, ", ")
	}
	if len(set.SourceCats) == 0 && len(set.StyleCats) == 0 {
		return ""
	}
	note := "sources " + name(set.SourceCats)
	if set.StyleFrom != config.StyleFromSources {
		note += "; styles " + name(set.StyleCats)
	}
	return note
}
