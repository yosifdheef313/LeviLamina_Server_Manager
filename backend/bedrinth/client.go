package bedrinth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"levilamina-server-manager/backend/lip"
	"levilamina-server-manager/backend/models"
)

const (
	// IndexURL points to the live LeviMC v5 mod catalog index (replaces dead lipr.levimc.org).
	IndexURL        = "https://levimc.org/api/v5/mods/index.json"
	WebBaseURL      = "https://levimc.org/mods/"
	CacheExpiration = 30 * time.Minute
)

// v5 index schema served by https://levimc.org/api/v5/mods/index.json
type v5IndexDoc struct {
	URL   string     `json:"url"`
	Mods  []v5ModRow `json:"mods"`
	Stats struct {
		Projects int `json:"projects"`
		Authors  int `json:"authors"`
		Versions int `json:"versions"`
	} `json:"stats"`
}

type v5ModRow struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Owner        string            `json:"owner"`
	Logo         string            `json:"logo"`
	Tags         []string          `json:"tags"`
	Side         []string          `json:"side"`
	Platform     []string          `json:"platform"`
	GameVersions []string          `json:"gameVersions"`
	Deps         map[string]string `json:"deps"`
	Kinds        []string          `json:"kinds"`
	Stars        int               `json:"stars"`
	Downloads    int               `json:"downloads"`
	License      string            `json:"license"`
	Updated      string            `json:"updated"`
	Created      string            `json:"created"`
	URL          string            `json:"url"`
	JSON         string            `json:"json"`
}

type v5DetailDoc struct {
	ID       string `json:"id"`
	Latest   struct {
		Version string `json:"version"`
	} `json:"latest"`
	Versions []struct {
		Version string `json:"version"`
		Tag     string `json:"tag"`
		Side    []string `json:"side"`
	} `json:"versions"`
	Releases []struct {
		Version string `json:"version"`
	} `json:"releases"`
	Variants []struct {
		Versions []struct {
			Version string `json:"version"`
		} `json:"versions"`
	} `json:"variants"`
}

// Legacy v1/v2 lipr schema kept as fallback for custom mirrors
type rawLegacyIndex struct {
	FormatVersion int                         `json:"format_version"`
	Packages      map[string]rawLegacyPackage `json:"packages"`
}

type rawLegacyPackage struct {
	StargazerCount int    `json:"stargazer_count"`
	UpdatedAt      string `json:"updated_at"`
	Info           struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
		AvatarURL   string   `json:"avatar_url"`
	} `json:"info"`
	Variants map[string]struct {
		Versions []string `json:"versions"`
	} `json:"variants"`
}

type BedrinthClient struct {
	indexURL    string
	lipClient   *lip.LipClient
	cacheLock   sync.RWMutex
	cachedList  []models.BedrinthPackage
	lastFetched time.Time
	httpClient  *http.Client
}

func NewBedrinthClient(lipClient *lip.LipClient) *BedrinthClient {
	return &BedrinthClient{
		indexURL:  IndexURL,
		lipClient: lipClient,
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

// parseIndexPayload parses either the live v5 mod index (`mods[]`) or legacy `packages{}` format.
func parseIndexPayload(bodyBytes []byte) ([]models.BedrinthPackage, error) {
	var v5 v5IndexDoc
	if err := json.Unmarshal(bodyBytes, &v5); err == nil && len(v5.Mods) > 0 {
		result := make([]models.BedrinthPackage, 0, len(v5.Mods))
		for _, m := range v5.Mods {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			// Merge tags and kinds cleanly without duplicates
			tagSet := make(map[string]bool)
			var tags []string
			for _, t := range m.Tags {
				if t != "" && !tagSet[t] {
					tagSet[t] = true
					tags = append(tags, t)
				}
			}
			for _, k := range m.Kinds {
				if k != "" && !tagSet[k] {
					tagSet[k] = true
					tags = append(tags, k)
				}
			}
			if tags == nil {
				tags = []string{}
			}

			projectURL := m.URL
			if projectURL == "" {
				projectURL = WebBaseURL + strings.TrimPrefix(m.ID, "/") + "/"
			}
			detailURL := m.JSON
			if detailURL == "" {
				detailURL = "https://levimc.org/api/v5/mods/" + strings.TrimPrefix(m.ID, "/") + "/index.json"
			}

			versions := make([]string, 0, len(m.GameVersions))
			// Note: full package version list is fetched on demand via GetPackageDetail;
			// leave Versions empty here so UI shows "latest" or loads real versions on click.
			_ = versions

			result = append(result, models.BedrinthPackage{
				Tooth:        m.ID,
				Name:         m.Name,
				Description:  m.Description,
				Owner:        m.Owner,
				AvatarURL:    m.Logo,
				ProjectURL:   projectURL,
				DetailURL:    detailURL,
				Tags:         tags,
				Kinds:        m.Kinds,
				Side:         m.Side,
				Platform:     m.Platform,
				GameVersions: m.GameVersions,
				Deps:         m.Deps,
				Stars:        m.Stars,
				Downloads:    m.Downloads,
				License:      m.License,
				UpdatedAt:    m.Updated,
				Versions:     []string{},
			})
		}
		sortPackages(result)
		return result, nil
	}

	// Fallback: legacy lipr index format
	var legacy rawLegacyIndex
	if err := json.Unmarshal(bodyBytes, &legacy); err != nil {
		return nil, fmt.Errorf("ERR_PKG_INDEX_INVALID: failed to parse Bedrinth index JSON: %w", err)
	}
	if len(legacy.Packages) == 0 {
		return nil, fmt.Errorf("ERR_PKG_INDEX_INVALID: Bedrinth index returned 0 packages")
	}

	result := make([]models.BedrinthPackage, 0, len(legacy.Packages))
	for tooth, pkg := range legacy.Packages {
		versionSet := make(map[string]struct{})
		for _, variant := range pkg.Variants {
			for _, v := range variant.Versions {
				if v != "" {
					versionSet[v] = struct{}{}
				}
			}
		}
		versions := make([]string, 0, len(versionSet))
		for v := range versionSet {
			versions = append(versions, v)
		}
		sort.Slice(versions, func(i, j int) bool {
			return lip.CompareVersions(versions[i], versions[j]) > 0
		})
		cleanTags := pkg.Info.Tags
		if cleanTags == nil {
			cleanTags = []string{}
		}
		result = append(result, models.BedrinthPackage{
			Tooth:       tooth,
			Name:        pkg.Info.Name,
			Description: pkg.Info.Description,
			AvatarURL:   pkg.Info.AvatarURL,
			ProjectURL:  WebBaseURL + strings.TrimPrefix(tooth, "/") + "/",
			Tags:        cleanTags,
			Stars:       pkg.StargazerCount,
			UpdatedAt:   pkg.UpdatedAt,
			Versions:    versions,
		})
	}
	sortPackages(result)
	return result, nil
}

func sortPackages(list []models.BedrinthPackage) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].Stars != list[j].Stars {
			return list[i].Stars > list[j].Stars
		}
		if list[i].Downloads != list[j].Downloads {
			return list[i].Downloads > list[j].Downloads
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
}

// GetPackages returns all indexed Bedrinth packages, cached in-memory and on-disk.
func (c *BedrinthClient) GetPackages() ([]models.BedrinthPackage, error) {
	c.cacheLock.RLock()
	if len(c.cachedList) > 0 && time.Since(c.lastFetched) < CacheExpiration {
		cp := make([]models.BedrinthPackage, len(c.cachedList))
		copy(cp, c.cachedList)
		c.cacheLock.RUnlock()
		return cp, nil
	}
	c.cacheLock.RUnlock()

	c.cacheLock.Lock()
	defer c.cacheLock.Unlock()

	if len(c.cachedList) > 0 && time.Since(c.lastFetched) < CacheExpiration {
		cp := make([]models.BedrinthPackage, len(c.cachedList))
		copy(cp, c.cachedList)
		return cp, nil
	}

	packages, err := c.fetchFromNetwork()
	if err == nil && len(packages) > 0 {
		c.cachedList = packages
		c.lastFetched = time.Now()
		_ = c.saveDiskCache(packages)
		return packages, nil
	}

	if cachedDisk, diskErr := c.loadDiskCache(); diskErr == nil && len(cachedDisk) > 0 {
		c.cachedList = cachedDisk
		c.lastFetched = time.Now()
		return cachedDisk, nil
	}

	if err != nil {
		return nil, fmt.Errorf("ERR_PKG_INDEX_UNAVAILABLE: failed to fetch Bedrinth package index: %w", err)
	}
	return nil, fmt.Errorf("ERR_PKG_INDEX_UNAVAILABLE: no packages available in Bedrinth index")
}

// ForceRefresh forces a fresh network fetch of the Bedrinth package index.
func (c *BedrinthClient) ForceRefresh() ([]models.BedrinthPackage, error) {
	c.cacheLock.Lock()
	defer c.cacheLock.Unlock()

	packages, err := c.fetchFromNetwork()
	if err == nil && len(packages) > 0 {
		c.cachedList = packages
		c.lastFetched = time.Now()
		_ = c.saveDiskCache(packages)
		return packages, nil
	}

	if len(c.cachedList) > 0 {
		return c.cachedList, nil
	}
	return nil, fmt.Errorf("ERR_PKG_INDEX_UNAVAILABLE: %w", err)
}

// GetPackageVersions fetches concrete published versions for a v5 package on demand.
func (c *BedrinthClient) GetPackageVersions(tooth string) ([]string, error) {
	if strings.TrimSpace(tooth) == "" {
		return nil, fmt.Errorf("ERR_PKG_NOT_FOUND: empty package id")
	}
	detailURL := "https://levimc.org/api/v5/mods/" + strings.TrimPrefix(tooth, "/") + "/index.json"
	req, err := http.NewRequest("GET", detailURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ERR_PKG_INDEX_UNAVAILABLE: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ERR_PKG_NOT_FOUND: detail endpoint returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}

	// Parse real v5 detail schema: `latest.version` + `versions[].{version, variants}`
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	serverSeen := make(map[string]bool)
	allSeen := make(map[string]bool)
	var serverVersions []string
	var allVersions []string
	addAll := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !allSeen[v] {
			allSeen[v] = true
			allVersions = append(allVersions, v)
		}
	}
	addServer := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !serverSeen[v] {
			serverSeen[v] = true
			serverVersions = append(serverVersions, v)
		}
	}
	hasServerWinVariant := func(obj map[string]any) bool {
		variants, ok := obj["variants"].(map[string]any)
		if !ok {
			return false
		}
		for _, listAny := range variants {
			list, ok := listAny.([]any)
			if !ok {
				continue
			}
			for _, item := range list {
				vm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				side, _ := vm["side"].(string)
				platform, _ := vm["platform"].(string)
				if strings.EqualFold(side, "server") && (platform == "" || strings.EqualFold(platform, "win-x64")) {
					return true
				}
			}
		}
		return false
	}

	if latest, ok := raw["latest"].(map[string]any); ok {
		if v, ok := latest["version"].(string); ok {
			addAll(v)
		}
	}
	if arr, ok := raw["versions"].([]any); ok {
		for _, item := range arr {
			switch t := item.(type) {
			case string:
				addAll(t)
			case map[string]any:
				if v, ok := t["version"].(string); ok {
					addAll(v)
					if hasServerWinVariant(t) {
						addServer(v)
					}
				}
			}
		}
	}
	// Legacy array fallback if a mirror returns `releases` as array
	if arr, ok := raw["releases"].([]any); ok {
		for _, item := range arr {
			switch t := item.(type) {
			case string:
				addAll(t)
			case map[string]any:
				if v, ok := t["version"].(string); ok {
					addAll(v)
				}
			}
		}
	}

	out := allVersions
	if len(serverVersions) > 0 {
		out = serverVersions
	}
	sort.Slice(out, func(i, j int) bool {
		return lip.CompareVersions(out[i], out[j]) > 0
	})
	return out, nil
}

func (c *BedrinthClient) fetchFromNetwork() ([]models.BedrinthPackage, error) {
	url := c.indexURL
	if url == "" {
		url = IndexURL
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0 (Windows NT 10.0; Win64; x64)")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP error %d: %s", resp.StatusCode, resp.Status)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 20*1024*1024))
	if err != nil {
		return nil, err
	}
	return parseIndexPayload(bodyBytes)
}

func (c *BedrinthClient) getCacheFilePath() string {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "bedrinth_index_v5.json")
	}
	dir := filepath.Join(userHome, ".llsm", "cache")
	_ = os.MkdirAll(dir, 0755)
	return filepath.Join(dir, "bedrinth_index_v5.json")
}

func (c *BedrinthClient) saveDiskCache(packages []models.BedrinthPackage) error {
	path := c.getCacheFilePath()
	data, err := json.Marshal(packages)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func (c *BedrinthClient) loadDiskCache() ([]models.BedrinthPackage, error) {
	path := c.getCacheFilePath()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var packages []models.BedrinthPackage
	if err := json.Unmarshal(data, &packages); err != nil {
		return nil, err
	}
	return packages, nil
}

// InstallPackage invokes lip install <tooth> (auto-installing/updating lip first).
func (c *BedrinthClient) InstallPackage(serverPath string, tooth string, version string) (lip.CommandResult, error) {
	pkgSpec := tooth
	if version != "" && !strings.EqualFold(version, "latest") {
		pkgSpec = fmt.Sprintf("%s@%s", tooth, version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	res, err := c.lipClient.RunLipCommand(ctx, serverPath, "install", pkgSpec, "-y")
	if res == nil {
		return lip.CommandResult{Success: false, Error: "nil result"}, err
	}
	return *res, err
}

// UninstallPackage invokes lip uninstall <tooth> on the target server.
func (c *BedrinthClient) UninstallPackage(serverPath string, tooth string) (lip.CommandResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	res, err := c.lipClient.RunLipCommand(ctx, serverPath, "uninstall", tooth, "-y")
	if res == nil {
		return lip.CommandResult{Success: false, Error: "nil result"}, err
	}
	return *res, err
}
