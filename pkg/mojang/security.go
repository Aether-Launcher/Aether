package mojang

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Aether-Launcher/Aether/pkg/netutil"
)

// FreeTypeStatus describes the lwjgl-freetype build referenced by a version
// profile. Minecraft2Shell is fixed in FreeType 2.15.0; Mojang published
// replacement lwjgl-freetype artifacts for 26.3 and 26.1/26.2 by updating the
// official version metadata.
type FreeTypeStatus struct {
	Library    string `json:"library"`
	Version    string `json:"version"`
	Vulnerable bool   `json:"vulnerable"`
	Fixed      bool   `json:"fixed"`
}

// SecurityRefreshResult reports whether a version profile was updated.
type SecurityRefreshResult struct {
	Updated bool           `json:"updated"`
	From    string         `json:"from"`
	To      string         `json:"to"`
	Status  FreeTypeStatus `json:"status"`
}

func isFreeTypeLibrary(name string) bool {
	return strings.HasPrefix(name, "org.lwjgl:lwjgl-freetype:")
}

// freeTypeBaseName strips the ":natives-*" classifier from a library name.
func freeTypeBaseName(name string) string {
	if i := strings.Index(name, ":natives-"); i >= 0 {
		return name[:i]
	}
	return name
}

func freeTypeVersion(name string) string {
	base := freeTypeBaseName(name)
	parts := strings.Split(base, ":")
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

func isKnownVulnerableFreeType(version string) bool {
	switch version {
	case "3.3.3", "3.4.1", "3.4.3":
		return true
	default:
		return false
	}
}

func isKnownFixedFreeType(version string) bool {
	// Mojang's fixed artifacts encode the bundled FreeType version in the
	// lwjgl-freetype version, e.g. 3.4.3-mojang-2.15.0.
	return strings.Contains(version, "2.15.")
}

// GetFreeTypeStatus inspects the version profile and reports whether it uses a
// known-vulnerable FreeType build.
func GetFreeTypeStatus(info *VersionInfo) FreeTypeStatus {
	status := FreeTypeStatus{}
	vulnerable := false
	fixed := false

	for _, lib := range info.Libraries {
		if !isFreeTypeLibrary(lib.Name) {
			continue
		}
		base := freeTypeBaseName(lib.Name)
		version := freeTypeVersion(lib.Name)
		if status.Library == "" || !strings.Contains(lib.Name, ":natives-") {
			status.Library = base
			status.Version = version
		}
		if isKnownVulnerableFreeType(version) {
			vulnerable = true
		}
		if isKnownFixedFreeType(version) {
			fixed = true
		}
	}

	status.Vulnerable = vulnerable
	status.Fixed = fixed && !vulnerable
	return status
}

func filterFreeTypeLibraries(libraries []Library) []Library {
	var out []Library
	for _, lib := range libraries {
		if isFreeTypeLibrary(lib.Name) {
			out = append(out, lib)
		}
	}
	return out
}

func sameFreeTypeLibraries(a, b []Library) bool {
	if len(a) != len(b) {
		return false
	}
	type key struct {
		name string
		path string
		sha1 string
	}
	seen := make(map[key]int, len(a))
	for _, lib := range a {
		seen[key{lib.Name, lib.Downloads.Artifact.Path, lib.Downloads.Artifact.Sha1}]++
	}
	for _, lib := range b {
		k := key{lib.Name, lib.Downloads.Artifact.Path, lib.Downloads.Artifact.Sha1}
		seen[k]--
		if seen[k] < 0 {
			return false
		}
	}
	return true
}

func replaceFreeTypeLibraries(info *VersionInfo, replacement []Library) {
	var out []Library
	inserted := false
	for _, lib := range info.Libraries {
		if isFreeTypeLibrary(lib.Name) {
			if !inserted {
				out = append(out, replacement...)
				inserted = true
			}
			continue
		}
		out = append(out, lib)
	}
	if !inserted {
		out = append(out, replacement...)
	}
	info.Libraries = out
}

// RefreshFreeTypeLibraries checks the official version metadata for a fixed
// lwjgl-freetype build and, when one is available, downloads it, re-extracts
// the native libraries, and rewrites version.json.
//
// It is deliberately a no-op for profiles that already use a fixed build. When
// the official metadata still points at the vulnerable build (for example,
// 1.21.11 at the time of writing), it returns the current vulnerable status
// without changing anything.
func RefreshFreeTypeLibraries(ctx context.Context, instanceDir string, info *VersionInfo) (SecurityRefreshResult, error) {
	result := SecurityRefreshResult{Status: GetFreeTypeStatus(info)}
	if !result.Status.Vulnerable {
		return result, nil
	}

	// Keep the metadata lookup short so an offline launch is not stuck waiting
	// on DNS. Once metadata is available, downloads may use the caller's longer
	// deadline.
	metaCtx, cancelMeta := context.WithTimeout(ctx, 6*time.Second)
	official, err := GetVersionInfoFreshContext(metaCtx, info.ID)
	cancelMeta()
	if err != nil {
		return result, fmt.Errorf("could not fetch official metadata for %s: %w", info.ID, err)
	}

	currentFT := filterFreeTypeLibraries(info.Libraries)
	officialFT := filterFreeTypeLibraries(official.Libraries)
	if len(officialFT) == 0 {
		return result, fmt.Errorf("official metadata for %s has no lwjgl-freetype libraries", info.ID)
	}
	if sameFreeTypeLibraries(currentFT, officialFT) {
		return result, nil
	}

	librariesDir := filepath.Join(instanceDir, "libraries")
	nativesDir := filepath.Join(instanceDir, "natives")

	for _, lib := range officialFT {
		if !IsLibraryAllowed(lib) {
			continue
		}
		if lib.Downloads.Artifact.Path == "" || lib.Downloads.Artifact.URL == "" {
			continue
		}
		dest := filepath.Join(librariesDir, lib.Downloads.Artifact.Path)
		if err := netutil.DownloadFile(ctx, lib.Downloads.Artifact.URL, dest, nil, lib.Downloads.Artifact.Sha1); err != nil {
			return result, fmt.Errorf("failed to download %s: %w", lib.Name, err)
		}
	}

	if err := ExtractNatives(officialFT, librariesDir, nativesDir); err != nil {
		return result, fmt.Errorf("failed to extract updated native libraries: %w", err)
	}

	replaceFreeTypeLibraries(info, officialFT)

	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return result, fmt.Errorf("failed to encode updated version metadata: %w", err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "version.json"), data, 0644); err != nil {
		return result, fmt.Errorf("failed to save updated version metadata: %w", err)
	}

	result.Updated = true
	result.From = result.Status.Version
	result.Status = GetFreeTypeStatus(info)
	result.To = result.Status.Version
	return result, nil
}
