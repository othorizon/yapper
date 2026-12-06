package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/blurt/team-server/internal/releases"
)

// localArtifact is one file found in the publish directory.
type localArtifact struct {
	Path string
	releases.Artifact
}

const (
	sparkleSigSuffix = ".sparkle-sig"
	tauriSigSuffix   = ".sig"
)

// scanDir finds the release files in dir (not recursive) and reads their size,
// sha256 and signature sidecars. Unknown files are reported to skipped.
func scanDir(dir string, skipped func(name string)) ([]localArtifact, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []localArtifact
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		lower := strings.ToLower(name)
		var a releases.Artifact
		var sigFile string
		switch {
		case strings.HasSuffix(lower, sparkleSigSuffix), strings.HasSuffix(lower, tauriSigSuffix):
			continue // read with the file it signs
		case strings.HasSuffix(lower, ".dmg"):
			arch, err := dmgArch(name)
			if err != nil {
				return nil, err
			}
			a = releases.Artifact{Platform: releases.PlatformMacOS, Arch: arch, Kind: releases.KindDMG}
			sigFile = name + sparkleSigSuffix
		case strings.HasSuffix(lower, "-setup.exe"):
			arch, err := windowsArch(name, len("-setup.exe"))
			if err != nil {
				return nil, err
			}
			a = releases.Artifact{Platform: releases.PlatformWindows, Arch: arch, Kind: releases.KindNSIS}
			sigFile = name + tauriSigSuffix
		case strings.HasSuffix(lower, ".msi"):
			arch, err := windowsArch(name, len(".msi"))
			if err != nil {
				return nil, err
			}
			a = releases.Artifact{Platform: releases.PlatformWindows, Arch: arch, Kind: releases.KindMSI}
		default:
			if skipped != nil {
				skipped(name)
			}
			continue
		}
		if !releases.ValidFileName(name) {
			return nil, fmt.Errorf("%s: file name not allowed in a release", name)
		}
		a.File = name
		path := filepath.Join(dir, name)
		if a.Size, a.SHA256, err = hashFile(path); err != nil {
			return nil, err
		}
		if sigFile != "" {
			sig, err := readSignature(filepath.Join(dir, sigFile))
			if err != nil {
				return nil, fmt.Errorf("%s: signature %s: %w", name, sigFile, err)
			}
			if a.Kind == releases.KindDMG {
				a.SparkleSignature = sparkleSignature(sig)
			} else {
				a.TauriSignature = sig
			}
		}
		out = append(out, localArtifact{Path: path, Artifact: a})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no .dmg, -setup.exe or .msi files in %s", dir)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out, nil
}

// dmgArch reads the arch from "...-universal.dmg", "...-arm64.dmg" or "...-x86_64.dmg".
func dmgArch(name string) (string, error) {
	base := name[:len(name)-len(".dmg")]
	for _, arch := range []string{releases.ArchUniversal, releases.ArchARM64, releases.ArchX86_64} {
		if strings.HasSuffix(base, "-"+arch) {
			return arch, nil
		}
	}
	return "", fmt.Errorf("%s: name must end in -universal.dmg, -arm64.dmg or -x86_64.dmg", name)
}

// windowsArch reads the arch from Tauri's "<name>_<version>_x64[_<lang>]" bundle names.
func windowsArch(name string, suffixLen int) (string, error) {
	for _, part := range strings.Split(name[:len(name)-suffixLen], "_") {
		switch part {
		case "x64":
			return releases.ArchX86_64, nil
		case "arm64", "aarch64", "x86":
			return "", fmt.Errorf("%s: Windows arch %s is not supported (x64 only)", name, part)
		}
	}
	return "", fmt.Errorf("%s: no _x64 arch in the file name", name)
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fmt.Errorf("read %s: %w", path, err)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func readSignature(path string) (string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", fmt.Errorf("missing")
	}
	if err != nil {
		return "", err
	}
	sig := strings.TrimSpace(string(b))
	if sig == "" {
		return "", fmt.Errorf("empty")
	}
	return sig, nil
}

// sparkleSignature accepts either the bare base64 signature (`sign_update -p`) or
// sign_update's default output, `sparkle:edSignature="…" length="…"`.
func sparkleSignature(s string) string {
	const marker = `sparkle:edSignature="`
	i := strings.Index(s, marker)
	if i < 0 {
		return s
	}
	rest := s[i+len(marker):]
	if j := strings.IndexByte(rest, '"'); j >= 0 {
		return rest[:j]
	}
	return s
}
