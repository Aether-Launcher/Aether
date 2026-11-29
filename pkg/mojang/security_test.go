package mojang

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestGetFreeTypeStatus(t *testing.T) {
	tests := []struct {
		name       string
		version    string
		vulnerable bool
		fixed      bool
	}{
		{name: "26.3 old", version: "3.4.3", vulnerable: true},
		{name: "26.1 old", version: "3.4.1", vulnerable: true},
		{name: "1.21.11", version: "3.3.3", vulnerable: true},
		{name: "26.3 fixed", version: "3.4.3-mojang-2.15.0", fixed: true},
		{name: "26.1 fixed", version: "3.4.1-mojang-2.15.0.3", fixed: true},
		{name: "unknown", version: "9.9.9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &VersionInfo{
				Libraries: []Library{testFreeTypeLibrary(tt.version, "artifact", "https://example.test/a.jar", "")},
			}
			status := GetFreeTypeStatus(info)
			if status.Version != tt.version {
				t.Fatalf("version: got %q, want %q", status.Version, tt.version)
			}
			if status.Vulnerable != tt.vulnerable {
				t.Fatalf("vulnerable: got %v, want %v", status.Vulnerable, tt.vulnerable)
			}
			if status.Fixed != tt.fixed {
				t.Fatalf("fixed: got %v, want %v", status.Fixed, tt.fixed)
			}
		})
	}
}

func TestRefreshFreeTypeLibrariesUpdatesMetadataAndNatives(t *testing.T) {
	tmp := t.TempDir()
	oldNative := filepath.Join(tmp, "natives", "freetype.dll")
	if err := os.MkdirAll(filepath.Dir(oldNative), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldNative, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	artifactJar := makeZip(t, map[string]string{"META-INF/MANIFEST.MF": "artifact"})
	nativeJar := makeZip(t, map[string]string{"freetype.dll": "new"})
	artifactSHA := sha1Hex(artifactJar)
	nativeSHA := sha1Hex(nativeJar)

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"versions": []map[string]string{
				{"id": "26.3", "url": srv.URL + "/26.3.json"},
			},
		})
	})
	mux.HandleFunc("/26.3.json", func(w http.ResponseWriter, r *http.Request) {
		artifact := testFreeTypeLibrary("3.4.3-mojang-2.15.0", "org/lwjgl/lwjgl-freetype/3.4.3-mojang-2.15.0/lwjgl-freetype.jar", srv.URL+"/artifact.jar", artifactSHA)
		native := testFreeTypeLibrary("3.4.3-mojang-2.15.0:natives-windows", "org/lwjgl/lwjgl-freetype/3.4.3-mojang-2.15.0/lwjgl-freetype-natives-windows.jar", srv.URL+"/natives.jar", nativeSHA)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":        "26.3",
			"libraries": []Library{artifact, native},
		})
	})
	mux.HandleFunc("/artifact.jar", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(artifactJar)
	})
	mux.HandleFunc("/natives.jar", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(nativeJar)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	oldURL := versionManifestURL
	versionManifestURL = srv.URL + "/manifest.json"
	defer func() { versionManifestURL = oldURL }()

	info := &VersionInfo{
		ID: "26.3",
		Libraries: []Library{
			testFreeTypeLibrary("3.4.3", "org/lwjgl/lwjgl-freetype/3.4.3/lwjgl-freetype.jar", srv.URL+"/old.jar", ""),
			{Name: "org.example:other:1.0"},
		},
	}

	result, err := RefreshFreeTypeLibraries(context.Background(), tmp, info)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Updated {
		t.Fatal("expected metadata to be updated")
	}
	if result.From != "3.4.3" || result.To != "3.4.3-mojang-2.15.0" {
		t.Fatalf("version transition: got %q -> %q", result.From, result.To)
	}
	if result.Status.Vulnerable || !result.Status.Fixed {
		t.Fatalf("unexpected status: %+v", result.Status)
	}

	data, err := os.ReadFile(filepath.Join(tmp, "version.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved VersionInfo
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	status := GetFreeTypeStatus(&saved)
	if status.Version != "3.4.3-mojang-2.15.0" || !status.Fixed {
		t.Fatalf("saved metadata not updated: %+v", status)
	}

	gotNative, err := os.ReadFile(oldNative)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotNative) != "new" {
		t.Fatalf("native was not overwritten: got %q", string(gotNative))
	}
}

func TestRefreshFreeTypeLibrariesNoopWhenAlreadyFixed(t *testing.T) {
	info := &VersionInfo{
		ID: "26.3",
		Libraries: []Library{
			testFreeTypeLibrary("3.4.3-mojang-2.15.0", "fixed.jar", "https://example.test/fixed.jar", ""),
		},
	}
	result, err := RefreshFreeTypeLibraries(context.Background(), t.TempDir(), info)
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated {
		t.Fatal("fixed profile should not be updated")
	}
	if result.Status.Vulnerable {
		t.Fatal("fixed profile should not be vulnerable")
	}
}

func testFreeTypeLibrary(version, path, url, sha string) Library {
	name := "org.lwjgl:lwjgl-freetype:" + version
	lib := Library{Name: name}
	lib.Downloads.Artifact.Path = path
	lib.Downloads.Artifact.URL = url
	lib.Downloads.Artifact.Sha1 = sha
	return lib
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}
