package templates

import (
	"embed"
	"fmt"
	"html/template"
	"strings"
	"time"

	"inventory/internal/models"
)

//go:embed layouts pages partials
var FS embed.FS

// funcMap provides common template helper functions.
var funcMap = template.FuncMap{
	"statusLabel":    models.StatusLabel,
	"categoryLabel":  models.CategoryLabel,
	"eventTypeLabel": models.EventTypeLabel,
	"eventTypeIcon":  models.EventTypeIcon,
	"reasonLabel":    models.ReasonLabel,
	"upper": strings.ToUpper,
	"lower": strings.ToLower,
	"slice": func(s string, i, j int) string {
		runes := []rune(s)
		if i < 0 {
			i = 0
		}
		if i >= len(runes) {
			return ""
		}
		if j > len(runes) {
			j = len(runes)
		}
		if j <= i {
			return ""
		}
		return string(runes[i:j])
	},
	"not": func(b bool) bool { return !b },
	"formatDate": func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Format("02 Jan 2006")
	},
	"formatDateTime": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format("02 Jan 2006, 15:04")
	},
	"formatDateTimePtr": func(t *time.Time) string {
		if t == nil || t.IsZero() {
			return "Never"
		}
		return t.Format("02 Jan 2006, 15:04")
	},
	"formatBytes": func(n int64) string {
		if n < 1024 {
			return fmt.Sprintf("%d B", n)
		}
		if n < 1024*1024 {
			return fmt.Sprintf("%.1f KB", float64(n)/1024)
		}
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	},
	"savings": func(orig, comp int64) int {
		if orig == 0 {
			return 0
		}
		return int(float64(orig-comp) / float64(orig) * 100)
	},
	"add": func(a, b int) int { return a + b },
	"sub": func(a, b int) int { return a - b },
	"seq": func(n int) []int {
		s := make([]int, n)
		for i := range s {
			s[i] = i + 1
		}
		return s
	},
	"isNeg": func(n int) bool { return n < 0 },
	"abs": func(n int) int {
		if n < 0 {
			return -n
		}
		return n
	},
	"deref": func(p *float64) float64 {
		if p == nil { return 0 }
		return *p
	},
}

// pageTemplates maps page names to their source files.
// Base layout and all partials are included in every page template set.
var pageTemplates = map[string]string{
	"login":           "pages/login.html",
	"totp_verify":     "pages/totp_verify.html",
	"totp_setup":      "pages/totp_setup.html",
	"dashboard":       "pages/dashboard.html",
	"assets_list":     "pages/assets_list.html",
	"asset_detail":    "pages/asset_detail.html",
	"asset_new":       "pages/asset_new.html",
	"checkout_search": "pages/checkout_search.html",
	"checkout_form":   "pages/checkout_form.html",
	"checkin_search":  "pages/checkin_search.html",
	"checkin_form":    "pages/checkin_form.html",
	"stock":           "pages/stock.html",
	"stock_detail":    "pages/stock_detail.html",
	"admin_users":     "pages/admin_users.html",
	"admin_audit":     "pages/admin_audit.html",
	"admin_export":    "pages/admin_export.html",
	"admin_settings":  "pages/admin_settings.html",
	"user_profile":    "pages/user_profile.html",
	"employees":       "pages/employees.html",
}

// standalonePages are rendered without the base layout.
var standalonePages = map[string]string{
	"print_label": "pages/print_label.html",
}

// Load parses and caches all template sets. Returns a map[name]*template.Template.
func Load() (map[string]*template.Template, error) {
	result := make(map[string]*template.Template, len(pageTemplates))

	partialFiles, err := listFiles("partials")
	if err != nil {
		return nil, fmt.Errorf("list partials: %w", err)
	}

	for name, pageFile := range pageTemplates {
		files := append([]string{"layouts/base.html"}, partialFiles...)
		files = append(files, pageFile)

		tmpl, err := template.New("base").Funcs(funcMap).ParseFS(FS, files...)
		if err != nil {
			return nil, fmt.Errorf("parse template %q: %w", name, err)
		}
		result[name] = tmpl
	}

	// Standalone pages (self-contained HTML, no base layout)
	for name, pageFile := range standalonePages {
		tmpl, err := template.New(name).Funcs(funcMap).ParseFS(FS, pageFile)
		if err != nil {
			return nil, fmt.Errorf("parse standalone template %q: %w", name, err)
		}
		result[name] = tmpl
	}

	return result, nil
}

// listFiles returns a slice of paths under a directory in the embedded FS.
func listFiles(dir string) ([]string, error) {
	entries, err := FS.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() {
			paths = append(paths, dir+"/"+e.Name())
		}
	}
	return paths, nil
}
