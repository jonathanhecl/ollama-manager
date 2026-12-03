package server

import (
	"net/url"
	"strings"
	"testing"
)

func TestUnwrapDDGResultURL(t *testing.T) {
	t.Run("uddg on lite redirect", func(t *testing.T) {
		const want = "https://go.dev/doc/tutorial/"
		href := "//duckduckgo.com/l/?uddg=" + url.QueryEscape(want) + "&rut=abc"
		got, ok := unwrapDDGResultURL(href)
		if !ok || got != want {
			t.Fatalf("unwrap(%q) = %q, %v; want %q, true", href, got, ok, want)
		}
	})
	t.Run("https direct", func(t *testing.T) {
		got, ok := unwrapDDGResultURL("https://example.org/path")
		if !ok || got != "https://example.org/path" {
			t.Fatalf("got %q, %v", got, ok)
		}
	})
	t.Run("ddg help rejected", func(t *testing.T) {
		_, ok := unwrapDDGResultURL("https://duckduckgo.com/duckduckgo-help-pages/company/ads")
		if ok {
			t.Fatal("expected ddg help to be rejected")
		}
	})
}

func TestExtractVisibleText(t *testing.T) {
	tests := []struct {
		name        string
		html        string
		wantTitle   string
		wantContain []string
		wantExclude []string
	}{
		{
			name: "strips navigation footer aside and prefers article",
			html: `<!doctype html><html><head><title>Flux Guide</title></head><body>
				<header><a href="/">Site Header Nav</a></header>
				<nav>Menu Item 1 Menu Item 2 Sidebar Links</nav>
				<aside>Related Ads and Promo Banner</aside>
				<div role="navigation">Breadcrumb Home Docs</div>
				<div aria-hidden="true">Hidden Accessibility Noise</div>
				<main><article>
					<header><h1>Flux Prompting Architecture</h1></header>
					<p>Flux uses dual text encoders (CLIP-L and T5-XXL) to process natural language descriptions with high spatial precision across complex scenes.</p>
					<h2>Subject Ordering</h2>
					<ul><li>Lead with primary subject and camera framing.</li><li>Describe action and lighting naturally without quality tag spam.</li></ul>
				</article></main>
				<footer>Copyright 2026 Example Corp Privacy Policy</footer>
			</body></html>`,
			wantTitle:   "Flux Guide",
			wantContain: []string{"## Flux Prompting Architecture", "CLIP-L and T5-XXL", "## Subject Ordering", "- Lead with primary subject"},
			wantExclude: []string{"Site Header Nav", "Menu Item 1", "Related Ads", "Breadcrumb Home", "Hidden Accessibility Noise", "Copyright 2026"},
		},
		{
			name:        "minimal html falls back cleanly",
			html:        `<html><head><title>Note</title></head><body>Short verified note.</body></html>`,
			wantTitle:   "Note",
			wantContain: []string{"Short verified note."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			title, body := extractVisibleText([]byte(tt.html))
			if title != tt.wantTitle {
				t.Fatalf("title = %q, want %q", title, tt.wantTitle)
			}
			for _, want := range tt.wantContain {
				if !strings.Contains(body, want) {
					t.Errorf("body missing %q; got:\n%s", want, body)
				}
			}
			for _, bad := range tt.wantExclude {
				if strings.Contains(body, bad) {
					t.Errorf("body unexpectedly included boilerplate %q; got:\n%s", bad, body)
				}
			}
		})
	}
}
