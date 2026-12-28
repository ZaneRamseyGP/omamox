package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesEmbeddedUIAndParityAssets(t *testing.T) {
	h := Handler()

	for _, tc := range []struct {
		path        string
		wantType    string
		wantSnippets []string
	}{
		{
			path:         "/",
			wantType:     "text/html",
			wantSnippets: []string{`<script src="/app.js"></script>`, `<link rel="stylesheet" href="/style.css">`},
		},
		{
			path:     "/app.js",
			wantType: "application/javascript",
			wantSnippets: []string{
				`default_auto_start`,
				`default_vcpus`,
				`default_memory_mb`,
				`default_disk_gb`,
				`host_mem_reserve_mb`,
				`host_disk_reserve_gb`,
				`max_vms`,
				`snapshot_keep`,
				`Host default`,
				`disk_only`,
				`/snapshots/prune`,
				`Headless VM — no virtual display (-vga none). Use Terminal or Serial Console.`,
			},
		},
		{
			path:         "/style.css",
			wantType:     "text/css",
			wantSnippets: []string{`.badge-headless`, `.size-pills.size-pills-4`, `.inline-check`, `.source-prompt-box`},
		},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d, want 200", tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.wantType) {
			t.Fatalf("GET %s: Content-Type=%q, want %q", tc.path, ct, tc.wantType)
		}
		body := rec.Body.String()
		for _, want := range tc.wantSnippets {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s: missing expected snippet %q", tc.path, want)
			}
		}
	}
}
