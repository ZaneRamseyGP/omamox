package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"omamox/internal/model"
)

func TestCheckAndStartImageUpdateCachingAndComparison(t *testing.T) {
	payload := []byte("omarchy-cloud-new-qcow2-payload")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])

	var manifestFetches atomic.Int32
	var version atomic.Value
	version.Store("2026.12.28.559")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cloud-edge/latest.json", "/cloud-edge-aarch64/latest.json":
			manifestFetches.Add(1)
			v := version.Load().(string)
			fmt.Fprintf(w, `{"version":"%s","channel":"cloud-edge","size":%d,"cloud":{"qcow2_url":"%s/cloud-%s.qcow2","sha256":"%s","size":%d}}`,
				v, len(payload), srv.URL, v, shaHex, len(payload))
		case "/cloud-2026.12.28.559.qcow2", "/cloud-2026.12.29.560.qcow2":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m, _ := newTestManager(t)
	m.ops.manifestBaseURL = srv.URL

	// 1. No omarchy-cloud image installed yet: available is false, latest metadata populated.
	info, err := m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (empty): %v", err)
	}
	if info.Available || info.CurrentName != "" || info.LatestVersion != "2026.12.28.559" || info.LatestName != "omarchy-cloud-2026.12.28.559" || info.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected empty update info: %+v", info)
	}
	if got := manifestFetches.Load(); got != 1 {
		t.Fatalf("expected 1 manifest fetch, got %d", got)
	}

	// 2. Install an older omarchy-cloud base image -> cached manifest immediately reports available=true without extra HTTP fetch.
	if err := m.store.PutImage(&model.Image{
		Name:      "omarchy-cloud-2026.12.27.558",
		Kind:      model.ImageKindBase,
		Format:    "qcow2",
		TinyReady: true,
		CreatedAt: time.Now().Add(-24 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("PutImage old: %v", err)
	}
	info, err = m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (cached): %v", err)
	}
	if !info.Available || info.CurrentName != "omarchy-cloud-2026.12.27.558" || info.LatestName != "omarchy-cloud-2026.12.28.559" {
		t.Fatalf("expected update available from cache: %+v", info)
	}
	if got := manifestFetches.Load(); got != 1 {
		t.Fatalf("expected cache hit (still 1 fetch), got %d", got)
	}

	// 3. ?refresh=1 bypasses the 10-minute cache and picks up newer version.
	version.Store("2026.12.29.560")
	info, err = m.CheckImageUpdate(true)
	if err != nil {
		t.Fatalf("CheckImageUpdate (refresh): %v", err)
	}
	if !info.Available || info.LatestVersion != "2026.12.29.560" || info.LatestName != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("expected refreshed version: %+v", info)
	}
	if got := manifestFetches.Load(); got != 2 {
		t.Fatalf("expected 2 fetches after refresh, got %d", got)
	}

	// 4. StartImageUpdate pulls the latest version via StartImagePull.
	job, err := m.StartImageUpdate()
	if err != nil {
		t.Fatalf("StartImageUpdate: %v", err)
	}
	done := waitPullJobDone(t, m, job.ID)
	if done.Status != "done" || done.Name != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("unexpected update pull job: %+v", done)
	}

	// 5. After pull completes, CheckImageUpdate reports available=false even while older image remains installed.
	info, err = m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (after pull): %v", err)
	}
	if info.Available || info.CurrentName != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("expected up-to-date after pull: %+v", info)
	}
}
