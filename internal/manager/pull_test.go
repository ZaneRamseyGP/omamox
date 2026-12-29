package manager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"omamox/internal/model"
)

func TestOmarchyISOShortcuts(t *testing.T) {
	for _, tc := range []struct {
		arch, release, edge string
	}{
		{"aarch64", "aarch64", "edge-aarch64"},
		{"x86_64", "x86", "edge"},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/"+tc.edge+"/latest.json" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, `{"version":"2026.12.28.559","url":"https://example.org/installer.iso","sha256":"expected"}`)
			}))
			defer srv.Close()
			m := &Manager{}
			m.ops.manifestBaseURL = srv.URL

			stable, err := m.resolvePullShortcutForArch(pullSpec{URL: "omarchy-iso"}, tc.arch)
			if err != nil {
				t.Fatal(err)
			}
			want := "https://iso.omarchy.org/" + defaultOmarchyISOName + "-" + tc.release + ".iso"
			if stable.URL != want || stable.Kind != model.ImageKindISO || stable.Name != defaultOmarchyISOName {
				t.Errorf("stable ISO = %+v, want %s", stable, want)
			}

			edge, err := m.resolvePullShortcutForArch(pullSpec{URL: "omarchy-iso-edge"}, tc.arch)
			if err != nil {
				t.Fatal(err)
			}
			if edge.URL != "https://example.org/installer.iso" || edge.Kind != model.ImageKindISO || edge.SHA256 != "expected" || edge.Name != "omarchy-edge-2026.12.28.559" {
				t.Errorf("unexpected edge ISO: %+v", edge)
			}
		})
	}
}
