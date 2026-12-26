// Package mods 提供模组版本存档的磁盘读写工具。
// 存档目录布局：<HOSTED_PATH>/mods/<gameId>/_versions/<modId>/<version>/
// 版本清单：  <HOSTED_PATH>/mods/<gameId>/_versions/<modId>/versions.json
package mods

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxVersions 是每个模组最多保留的历史版本数量。
const MaxVersions = 5

// VersionsFolder 是版本存档目录名，需在模组扫描与下载打包时排除。
const VersionsFolder = "_versions"

// VersionEntry 描述一个历史版本。
type VersionEntry struct {
	Version    string    `json:"version"`
	UploadedAt time.Time `json:"uploaded_at"`
}

// VersionsFile 是 versions.json 的结构。
type VersionsFile struct {
	Versions []VersionEntry `json:"versions"`
}

// ModDir 返回某个模组的当前目录。
func ModDir(hosted_path string, game_id string, mod_id string) string {
	return filepath.Join(hosted_path, "mods", game_id, mod_id)
}

// VersionsDir 返回某个模组的版本存档根目录。
func VersionsDir(hosted_path string, game_id string, mod_id string) string {
	return filepath.Join(hosted_path, "mods", game_id, VersionsFolder, mod_id)
}

// VersionDir 返回某个具体版本的存档目录。
func VersionDir(hosted_path string, game_id string, mod_id string, version string) string {
	return filepath.Join(VersionsDir(hosted_path, game_id, mod_id), SafeVersion(version))
}

// ReadVersions 读取版本清单，缺失或损坏时返回空列表。
func ReadVersions(hosted_path string, game_id string, mod_id string) []VersionEntry {
	raw, err := os.ReadFile(filepath.Join(VersionsDir(hosted_path, game_id, mod_id), "versions.json"))
	if err != nil {
		return []VersionEntry{}
	}

	var file VersionsFile
	if json.Unmarshal(raw, &file) != nil {
		return []VersionEntry{}
	}
	if file.Versions == nil {
		return []VersionEntry{}
	}
	return file.Versions
}

// SafeVersion 把版本号转换为安全的单层目录名。
func SafeVersion(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return "unknown"
	}

	var b strings.Builder
	for _, r := range version {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 40 {
			break
		}
	}

	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "unknown"
	}
	return out
}

// ArchiveVersion 把当前模组目录复制到版本存档中，并更新 versions.json。
// 复制失败时返回错误，但不会影响正在进行的上传流程。
func ArchiveVersion(hosted_path string, game_id string, mod_id string, version string) error {
	src := ModDir(hosted_path, game_id, mod_id)
	if info, err := os.Stat(filepath.Join(src, "mod.json")); err != nil || info.IsDir() {
		return nil
	}

	safe := SafeVersion(version)
	target := filepath.Join(VersionsDir(hosted_path, game_id, mod_id), safe)
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if err := copyTree(src, target); err != nil {
		return err
	}

	versions := ReadVersions(hosted_path, game_id, mod_id)
	kept := make([]VersionEntry, 0, MaxVersions+1)
	kept = append(kept, VersionEntry{Version: version, UploadedAt: time.Now()})
	seen := map[string]bool{version: true}
	for _, entry := range versions {
		if seen[entry.Version] {
			continue
		}
		seen[entry.Version] = true
		kept = append(kept, entry)
		if len(kept) >= MaxVersions {
			break
		}
	}

	// 清理超出保留数量的旧版本目录。
	for _, entry := range versions {
		still_seen := false
		for _, item := range kept {
			if item.Version == entry.Version {
				still_seen = true
				break
			}
		}
		if !still_seen {
			_ = os.RemoveAll(filepath.Join(VersionsDir(hosted_path, game_id, mod_id), SafeVersion(entry.Version)))
		}
	}

	file := VersionsFile{Versions: kept}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}

	dir := VersionsDir(hosted_path, game_id, mod_id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "versions.json"), raw, 0644)
}

// copyTree 递归复制目录，跳过版本存档目录与安全扫描 sidecar。
func copyTree(src string, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, rel_err := filepath.Rel(src, path)
		if rel_err != nil {
			return rel_err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0755)
		}

		name := entry.Name()
		if name == VersionsFolder || strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0755)
		}

		raw, read_err := os.ReadFile(path)
		if read_err != nil {
			return read_err
		}
		return os.WriteFile(target, raw, 0644)
	})
}
