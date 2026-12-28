package manager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"omamox/internal/model"
)

const imageUpdateCacheTTL = 10 * time.Minute

type cachedCloudManifest struct {
	fetchedAt time.Time
	version   string
	name      string
	url       string
	sha256    string
	sizeBytes int64
}

func firstPositiveInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func (m *Manager) resolveLatestCloudManifest(refresh bool) (cachedCloudManifest, error) {
	if !refresh {
		m.updateMu.Lock()
		if m.updateCache != nil && time.Since(m.updateCache.fetchedAt) < imageUpdateCacheTTL {
			hit := *m.updateCache
			m.updateMu.Unlock()
			return hit, nil
		}
		m.updateMu.Unlock()
	}

	arch := hostArchName()
	channel := "cloud-edge"
	if arch == "aarch64" {
		channel = "cloud-edge-aarch64"
	}
	manifestURL := fmt.Sprintf("%s/%s/latest.json", m.manifestBase(), channel)
	mf, err := fetchOmarchyManifest(manifestURL)
	if err != nil {
		return cachedCloudManifest{}, err
	}

	imgURL, imgSHA, imgVer, imgSize := pickCloudEntry(mf.Cloud, arch)
	imgURL = firstNonEmpty(imgURL, mf.URL)
	imgSHA = firstNonEmpty(imgSHA, mf.SHA256)
	imgVer = firstNonEmpty(imgVer, mf.Version)
	imgSize = firstPositiveInt64(imgSize, mf.Size, mf.SizeBytes)
	if imgURL == "" {
		return cachedCloudManifest{}, fmt.Errorf("%w: Omarchy Cloud image (%s/%s) not found in latest.json", ErrNotFound, channel, arch)
	}

	latestName := "omarchy-cloud"
	if imgVer != "" {
		latestName = "omarchy-cloud-" + imgVer
	}

	entry := cachedCloudManifest{
		fetchedAt: time.Now(),
		version:   imgVer,
		name:      latestName,
		url:       imgURL,
		sha256:    imgSHA,
		sizeBytes: imgSize,
	}

	m.updateMu.Lock()
	cp := entry
	m.updateCache = &cp
	m.updateMu.Unlock()

	return entry, nil
}

func currentInstalledCloudImage(imgs []*model.Image, latestName string) (currentName string, hasLatest bool) {
	var cloudImgs []*model.Image
	for _, img := range imgs {
		if img == nil || img.Kind != model.ImageKindBase {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(img.Name), "omarchy-cloud") {
			continue
		}
		if latestName != "" && img.Name == latestName {
			return img.Name, true
		}
		cloudImgs = append(cloudImgs, img)
	}
	if len(cloudImgs) == 0 {
		return "", false
	}
	sort.Slice(cloudImgs, func(i, j int) bool {
		if !cloudImgs[i].CreatedAt.Equal(cloudImgs[j].CreatedAt) {
			return cloudImgs[i].CreatedAt.After(cloudImgs[j].CreatedAt)
		}
		return cloudImgs[i].Name > cloudImgs[j].Name
	})
	return cloudImgs[0].Name, false
}

// CheckImageUpdate fetches the latest Omarchy Cloud manifest (with a 10-minute
// in-memory cache unless refresh is true) and compares it against installed
// omarchy-cloud* base images.
func (m *Manager) CheckImageUpdate(refresh bool) (*model.ImageUpdateInfo, error) {
	latest, err := m.resolveLatestCloudManifest(refresh)
	if err != nil {
		return nil, err
	}

	currentName, hasLatest := currentInstalledCloudImage(m.store.ListImages(), latest.name)
	available := currentName != "" && !hasLatest && latest.name != ""

	return &model.ImageUpdateInfo{
		Available:     available,
		CurrentName:   currentName,
		LatestVersion: latest.version,
		LatestName:    latest.name,
		SizeBytes:     latest.sizeBytes,
		URL:           latest.url,
	}, nil
}

// StartImageUpdate pulls the latest upstream Omarchy Cloud base image via StartImagePull.
func (m *Manager) StartImageUpdate() (*model.PullJob, error) {
	latest, err := m.resolveLatestCloudManifest(true)
	if err != nil {
		return nil, err
	}
	arch := hostArchName()
	return m.StartImagePull(model.PullImageRequest{
		URL:         latest.url,
		Name:        latest.name,
		Kind:        model.ImageKindBase,
		Description: strings.TrimSpace(fmt.Sprintf("Omarchy Cloud %s (%s)", latest.version, arch)),
		TinyReady:   true,
		SHA256:      latest.sha256,
	})
}
