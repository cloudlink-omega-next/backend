package v1

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cloudlink-omega/backend/pkg/mods"
	"github.com/cloudlink-omega/storage/pkg/common"
	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/log"
	"github.com/oklog/ulid/v2"
)

// hostedModEntry 描述磁盘上属于某个游戏的一个模组，供开发者面板展示。
type hostedModEntry struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Version        string   `json:"version"`
	Author         string   `json:"author"`
	DefaultEnabled bool     `json:"default_enabled"`
	Permissions    []string `json:"permissions"`
	Warnings       []string `json:"warnings"`
	Status         string   `json:"status"`
}

// modScanSidecar 是安全扫描报告在模组目录中的文件名（隐藏文件，不会随下载包分发）。
const modScanSidecar = ".cml-scan.json"

// modScanTextLimit 限制参与代码扫描的单个文本文件大小。
const modScanTextLimit = 2 * 1024 * 1024

// modScanReport 是 mod 安全扫描的结果。
type modScanReport struct {
	Warnings    []string  `json:"warnings"`
	Permissions []string  `json:"permissions"`
	ScannedAt   time.Time `json:"scanned_at"`
}

// blockedModExtensions 列出禁止随模组分发的可执行 / 安装包文件类型。
var blockedModExtensions = map[string]bool{
	".exe": true, ".dll": true, ".bat": true, ".cmd": true, ".com": true,
	".msi": true, ".scr": true, ".pif": true, ".cpl": true, ".hta": true,
	".jar": true, ".vbs": true, ".vbe": true, ".wsf": true, ".wsh": true,
	".ps1": true, ".sh": true, ".reg": true, ".lnk": true, ".apk": true,
}

// textModExtensions 是需要进行危险代码模式扫描的文本文件类型。
var textModExtensions = map[string]bool{
	".js": true, ".mjs": true, ".cjs": true, ".json": true, ".html": true,
	".htm": true, ".css": true, ".txt": true, ".md": true, ".svg": true, ".xml": true,
}

// dangerousModPatterns 是需要向开发者提示的风险代码模式。
var dangerousModPatterns = []struct {
	Label   string
	Pattern string
}{
	{"eval()", "eval("},
	{"new Function()", "new function("},
	{"document.cookie", "document.cookie"},
	{"importScripts()", "importscripts("},
	{"XMLHttpRequest", "xmlhttprequest"},
	{"WebSocket", "new websocket("},
	{"remote script injection", "<script src=\"http"},
	{"remote script injection", "<script src='http"},
}

// allowedModPermissions 是 mod.json 中允许声明的权限名。
var allowedModPermissions = map[string]bool{
	"network": true,
	"storage": true,
	"dom":     true,
	"audio":   true,
	"assets":  true,
	"game":    true,
	"console": true,
}

// readHostedModScan 读取模组目录中的安全扫描报告，缺失时返回空报告。
func readHostedModScan(dir string) modScanReport {
	report := modScanReport{}
	raw, err := os.ReadFile(filepath.Join(dir, modScanSidecar))
	if err != nil {
		return report
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return modScanReport{}
	}
	return report
}

// scanModPackage 检查模组包内容：拒绝可执行文件，扫描危险代码并读取权限声明。
func scanModPackage(dir string, manifest map[string]any) (*modScanReport, error) {
	report := &modScanReport{ScannedAt: time.Now()}
	seen := map[string]bool{}

	walk_err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}

		rel, rel_err := filepath.Rel(dir, path)
		if rel_err != nil {
			return rel_err
		}
		rel = filepath.ToSlash(rel)
		if rel == modScanSidecar {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if blockedModExtensions[ext] {
			return fmt.Errorf("the mod package contains a disallowed file type: %s", rel)
		}
		if !textModExtensions[ext] {
			return nil
		}

		info, info_err := entry.Info()
		if info_err != nil || info.Size() > modScanTextLimit {
			return nil
		}
		raw, read_err := os.ReadFile(path)
		if read_err != nil {
			return nil
		}

		lower := strings.ToLower(string(raw))
		for _, rule := range dangerousModPatterns {
			if !strings.Contains(lower, rule.Pattern) {
				continue
			}
			key := rel + "|" + rule.Label
			if seen[key] {
				continue
			}
			seen[key] = true
			report.Warnings = append(report.Warnings, rel+": "+rule.Label)
			if len(report.Warnings) >= 50 {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if walk_err != nil {
		return nil, walk_err
	}

	// 读取可选的权限声明，未知权限只提示不阻断上传。
	permission_seen := map[string]bool{}
	if raw, ok := manifest["permissions"].([]any); ok {
		for _, item := range raw {
			perm, _ := item.(string)
			perm = strings.TrimSpace(perm)
			if perm == "" || permission_seen[perm] {
				continue
			}
			permission_seen[perm] = true
			report.Permissions = append(report.Permissions, perm)
			if !allowedModPermissions[perm] {
				report.Warnings = append(report.Warnings, "mod.json: unknown permission \""+perm+"\"")
			}
			if len(report.Permissions) >= 32 {
				break
			}
		}
	}

	return report, nil
}

// writeModScanReport 把扫描结果写入模组目录，供市场页面与开发者面板展示。
func writeModScanReport(dir string, report *modScanReport) error {
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, modScanSidecar), raw, 0644)
}

// modsIndexFile 与 CML 加载器使用的 index.json 结构保持一致。
type modsIndexFile struct {
	LoaderAPI string              `json:"loaderApi"`
	Mods      []modsIndexFileItem `json:"mods"`
}

type modsIndexFileItem struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// validModID 限制模组 ID 只能是安全的单层目录名。
func validModID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 64 || id == "." || id == ".." || strings.HasPrefix(id, ".") {
		return false
	}
	return !strings.Contains(id, "/") && !strings.Contains(id, `\`)
}

// modManifestString 读取 mod.json 中的字符串字段。
func modManifestString(manifest map[string]any, key string, fallback string) string {
	if v, ok := manifest[key].(string); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

// scanHostedMods 扫描 <HOSTED_PATH>/mods/<gameID> 下所有含 mod.json 的目录。
func scanHostedMods(hosted_path string, game_id string) []hostedModEntry {
	base := filepath.Join(hosted_path, "mods", game_id)

	defaults := map[string]bool{}
	if raw, err := os.ReadFile(filepath.Join(base, "index.json")); err == nil {
		var index modsIndexFile
		if json.Unmarshal(raw, &index) == nil {
			for _, item := range index.Mods {
				defaults[item.ID] = item.Enabled
			}
		}
	}

	dirs, err := os.ReadDir(base)
	if err != nil {
		return []hostedModEntry{}
	}

	entries := []hostedModEntry{}
	for _, dir := range dirs {
		if !dir.IsDir() || !validModID(dir.Name()) {
			continue
		}

		raw, err := os.ReadFile(filepath.Join(base, dir.Name(), "mod.json"))
		if err != nil {
			continue
		}

		var manifest map[string]any
		if json.Unmarshal(raw, &manifest) != nil {
			continue
		}

		scan := readHostedModScan(filepath.Join(base, dir.Name()))

		entries = append(entries, hostedModEntry{
			ID:             dir.Name(),
			Name:           modManifestString(manifest, "name", dir.Name()),
			Version:        modManifestString(manifest, "version", ""),
			Author:         modManifestString(manifest, "author", ""),
			DefaultEnabled: defaults[dir.Name()],
			Permissions:    scan.Permissions,
			Warnings:       scan.Warnings,
		})
	}

	sort.SliceStable(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	return entries
}

// gameForDeveloper 校验游戏存在且当前用户属于其开发者账户。
func (a *APIv1) gameForDeveloper(c *fiber.Ctx) (*types.DeveloperGame, bool) {
	game := a.Database.GetGame(c.Params("id"))
	if game == nil {
		APIResult(c, fiber.StatusNotFound, "Game not found!", nil)
		return nil, false
	}

	developer := a.Database.GetDeveloper(game.DeveloperID)
	claims := a.ParentServer.Authorization.GetNormalClaims(c)
	if developer == nil || claims == nil || !isDeveloperMember(developer, claims.ULID) {
		APIResult(c, fiber.StatusForbidden, "You are not a member of this developer account.", nil)
		return nil, false
	}

	return game, true
}

/*
 * Lists the mods installed for one of the caller's games.
 * GET /api/v1/developer/games/:id/mods
 *
 * Response: application/json
 * 200 OK
 *	{
 *		"result": "OK",
 *		"data": [{"id": "...", "name": "...", "version": "...", ...}]
 *	}
 */
func (a *APIv1) GetGameMods(c *fiber.Ctx) error {
	if !a.ParentServer.Authorization.ValidFromNormal(c) {
		return APIResult(c, fiber.StatusUnauthorized, "Not logged in!", nil)
	}

	game, ok := a.gameForDeveloper(c)
	if !ok {
		return nil
	}

	entries := scanHostedMods(a.ParentServer.HostedPath, game.ID)

	// 标注管理员下架的 mod，便于开发者在面板中识别。
	if states, err := a.Database.GetModStates(game.ID); err == nil {
		for i := range entries {
			entries[i].Status = "active"
			if state, exists := states[entries[i].ID]; exists {
				entries[i].Status = state.Status
			}
		}
	}

	return APIResult(c, fiber.StatusOK, "OK", entries)
}

/*
 * Uploads a mod package for one of the caller's games.
 * POST /api/v1/developer/games/:id/mods
 *
 * Body Types: Multipart Form
 *
 * Content:
 *
 *	"mod": (zip archive with mod.json at its root)
 *
 * Re-uploading the same mod ID replaces the existing mod, which keeps the
 * default-enabled flag from index.json untouched.
 *
 * Response: application/json
 * 200 OK
 *	{
 *		"result": "OK",
 *		"data": "(Mod ID)"
 *	}
 */
func (a *APIv1) UploadMod(c *fiber.Ctx) error {
	if !a.ParentServer.Authorization.ValidFromNormal(c) {
		return APIResult(c, fiber.StatusUnauthorized, "Not logged in!", nil)
	}

	claims := a.ParentServer.Authorization.GetNormalClaims(c)

	game, ok := a.gameForDeveloper(c)
	if !ok {
		return nil
	}

	file, err := c.FormFile("mod")
	if err != nil {
		return APIResult(c, fiber.StatusBadRequest, "A mod package (.zip) is required.", nil)
	}
	if !strings.HasSuffix(strings.ToLower(file.Filename), ".zip") {
		return APIResult(c, fiber.StatusBadRequest, "The mod package must be a .zip file.", nil)
	}
	if file.Size > max_upload_size {
		return APIResult(c, fiber.StatusBadRequest, "The mod package must be smaller than 64MB.", nil)
	}

	tmp_file, err := os.CreateTemp("", "clomega-mod-*.zip")
	if err != nil {
		return APIResult(c, fiber.StatusInternalServerError, "Failed to store the uploaded mod package.", nil)
	}
	tmp_path := tmp_file.Name()
	tmp_file.Close()
	defer os.Remove(tmp_path)

	if err := c.SaveFile(file, tmp_path); err != nil {
		return APIResult(c, fiber.StatusInternalServerError, "Failed to store the uploaded mod package.", nil)
	}

	// 暂存目录放在 hosted 目录内，避免跨磁盘 rename 失败。
	staging := filepath.Join(a.ParentServer.HostedPath, "mods", ".staging-"+ulid.Make().String())
	defer os.RemoveAll(staging)

	if err := extractModArchive(tmp_path, staging); err != nil {
		return APIResult(c, fiber.StatusBadRequest, "Invalid mod package: "+err.Error(), nil)
	}

	raw, err := os.ReadFile(filepath.Join(staging, "mod.json"))
	if err != nil {
		return APIResult(c, fiber.StatusBadRequest, "Invalid mod package: mod.json was not found at the root of the archive.", nil)
	}

	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return APIResult(c, fiber.StatusBadRequest, "Invalid mod package: mod.json is not valid JSON.", nil)
	}

	// 模组 ID 优先取表单字段，其次取 mod.json 的 id 字段。
	mod_id := strings.TrimSpace(c.FormValue("id"))
	if mod_id == "" {
		mod_id = modManifestString(manifest, "id", "")
	}
	if !validModID(mod_id) {
		return APIResult(c, fiber.StatusBadRequest, "A valid mod ID is required in the \"id\" field of mod.json.", nil)
	}

	// 安全扫描：拒绝可执行文件，记录危险代码与权限声明。
	report, err := scanModPackage(staging, manifest)
	if err != nil {
		return APIResult(c, fiber.StatusBadRequest, "Invalid mod package: "+err.Error(), nil)
	}

	// 目录名与 manifest 的 id 必须一致，加载器据此拼接 baseUrl。
	manifest["id"] = mod_id
	updated, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return APIResult(c, fiber.StatusInternalServerError, "Failed to prepare the mod manifest.", nil)
	}
	if err := os.WriteFile(filepath.Join(staging, "mod.json"), updated, 0644); err != nil {
		return APIResult(c, fiber.StatusInternalServerError, "Failed to prepare the mod manifest.", nil)
	}

	base := filepath.Join(a.ParentServer.HostedPath, "mods", game.ID)
	if err := os.MkdirAll(base, 0755); err != nil {
		log.Errorf("[CML] failed to create mod dir %s: %v", base, err)
		return APIResult(c, fiber.StatusInternalServerError, "Failed to store the mod package.", nil)
	}

	// 同一模组 ID 重复上传视为更新：先把旧版本归档，再替换目录。
	dest := filepath.Join(base, mod_id)
	new_version := modManifestString(manifest, "version", "")
	old_version := ""
	if raw, err := os.ReadFile(filepath.Join(dest, "mod.json")); err == nil {
		var previous map[string]any
		if json.Unmarshal(raw, &previous) == nil {
			old_version = modManifestString(previous, "version", "")
		}
	}
	if old_version != "" && old_version != new_version {
		if err := mods.ArchiveVersion(a.ParentServer.HostedPath, game.ID, mod_id, old_version); err != nil {
			log.Warnf("[CML] failed to archive mod %s/%s@%s: %v", game.ID, mod_id, old_version, err)
		}
	}

	if err := os.RemoveAll(dest); err != nil {
		log.Errorf("[CML] failed to clear existing mod %s: %v", dest, err)
		return APIResult(c, fiber.StatusInternalServerError, "Failed to store the mod package.", nil)
	}
	if err := os.Rename(staging, dest); err != nil {
		log.Errorf("[CML] failed to move mod into place %s -> %s: %v", staging, dest, err)
		return APIResult(c, fiber.StatusInternalServerError, "Failed to store the mod package.", nil)
	}

	if err := appendModToIndex(base, mod_id); err != nil {
		// index.json 只描述默认启用集合，写入失败不影响模组本身。
		log.Warnf("[CML] failed to update index.json for %s: %v", game.ID, err)
	}

	// 扫描报告随模组一同落盘，市场与开发者面板据此展示权限与风险提示。
	if err := writeModScanReport(dest, report); err != nil {
		log.Warnf("[CML] failed to write scan report for %s/%s: %v", game.ID, mod_id, err)
	}

	// 版本更新时通知收藏了该 mod 的用户。
	if old_version != "" && new_version != "" && old_version != new_version {
		if ids, err := a.Database.ListModFavoriteUserIDs(game.ID, mod_id); err == nil {
			label := modManifestString(manifest, "name", mod_id)
			for _, uid := range ids {
				_ = a.Database.DB.Create(&types.Notification{
					ID:      ulid.Make().String(),
					UserID:  uid,
					Type:    "mod_update",
					Message: "Mod " + label + " (" + game.Name + ") has been updated to version " + new_version + ".",
				}).Error
			}
		}
	}

	common.LogEvent(a.ParentServer.DB.DB, &types.UserEvent{
		UserID:     claims.ULID,
		EventID:    "mod_uploaded",
		Details:    "Uploaded mod " + mod_id + " for game " + game.Name + " (" + game.ID + ")",
		Successful: true,
	})

	if len(report.Warnings) > 0 {
		common.LogEvent(a.ParentServer.DB.DB, &types.UserEvent{
			UserID:     claims.ULID,
			EventID:    "mod_security_warning",
			Details:    "Mod " + mod_id + " (" + game.ID + "): " + strings.Join(report.Warnings, "; "),
			Successful: true,
		})
	}

	return APIResult(c, fiber.StatusOK, "OK", fiber.Map{
		"id":          mod_id,
		"permissions": report.Permissions,
		"warnings":    report.Warnings,
	})
}

// appendModToIndex 把新模组追加到 index.json（默认不启用），已存在时保留原有状态。
func appendModToIndex(base_dir string, mod_id string) error {
	index_path := filepath.Join(base_dir, "index.json")
	index := modsIndexFile{LoaderAPI: "1"}

	if raw, err := os.ReadFile(index_path); err == nil {
		_ = json.Unmarshal(raw, &index)
	}
	if index.LoaderAPI == "" {
		index.LoaderAPI = "1"
	}

	for _, item := range index.Mods {
		if item.ID == mod_id {
			return nil
		}
	}

	index.Mods = append(index.Mods, modsIndexFileItem{ID: mod_id, Enabled: false})
	raw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(index_path, raw, 0644)
}

// extractModArchive 解压模组包。与 extractGameArchive 的区别在于：它以 mod.json
// 作为根标志，只含一个顶层目录的模组包不会被误判为“外层包装目录”而被剥离。
func extractModArchive(archive_path string, dest_dir string) error {
	reader, err := zip.OpenReader(archive_path)
	if err != nil {
		return fmt.Errorf("the archive could not be read")
	}
	defer reader.Close()

	if len(reader.File) > max_zip_entries {
		return fmt.Errorf("the archive contains too many files")
	}

	prefix := modArchiveRootPrefix(reader.File)

	if err := os.MkdirAll(dest_dir, 0755); err != nil {
		return fmt.Errorf("the archive could not be extracted")
	}

	var total uint64
	for _, entry := range reader.File {
		normalized := strings.ReplaceAll(entry.Name, "\\", "/")
		name := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(normalized, prefix)))
		if name == "." || name == "" {
			continue
		}
		if name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) || filepath.IsAbs(name) {
			return fmt.Errorf("the archive contains an invalid path")
		}

		target := filepath.Join(dest_dir, name)
		if !strings.HasPrefix(target, filepath.Clean(dest_dir)+string(os.PathSeparator)) {
			return fmt.Errorf("the archive contains an invalid path")
		}

		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return fmt.Errorf("the archive could not be extracted")
			}
			continue
		}

		total += entry.UncompressedSize64
		if total > max_unzip_size {
			return fmt.Errorf("the archive is too large when extracted")
		}

		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return fmt.Errorf("the archive could not be extracted")
		}
		if err := writeZipEntry(entry, target); err != nil {
			return fmt.Errorf("the archive could not be extracted")
		}
	}

	return nil
}

// DeveloperModStats 返回开发者游戏下每个模组的统计明细：总量、趋势与评分分布。
// GET /api/v1/developer/games/:id/mods/stats
func (a *APIv1) DeveloperModStats(c *fiber.Ctx) error {
	if !a.ParentServer.Authorization.ValidFromNormal(c) {
		return APIResult(c, fiber.StatusUnauthorized, "Not logged in!", nil)
	}

	game, ok := a.gameForDeveloper(c)
	if !ok {
		return nil
	}

	entries := scanHostedMods(a.ParentServer.HostedPath, game.ID)
	stats, _ := a.Database.GetModStats(game.ID)
	reviews, _ := a.Database.GetModReviewSummary(game.ID)
	states, _ := a.Database.GetModStates(game.ID)

	type trendPoint struct {
		Day       string `json:"day"`
		Downloads int64  `json:"downloads"`
		Enables   int64  `json:"enables"`
	}

	items := make([]fiber.Map, 0, len(entries))
	for _, entry := range entries {
		var downloads, enables int64
		if stat := stats[entry.ID]; stat != nil {
			downloads = stat.Downloads
			enables = stat.Enables
		}

		var review_count int64
		var rating float64
		if summary := reviews[entry.ID]; summary != nil {
			review_count = summary.Count
			rating = summary.Average
		}

		favorites, _ := a.Database.CountModFavorites(game.ID, entry.ID)
		distribution, _ := a.Database.GetModRatingDistribution(game.ID, entry.ID)
		daily, _ := a.Database.GetModDailyStats(game.ID, entry.ID, 14)

		by_day := make(map[string]*types.ModStatDaily, len(daily))
		for _, row := range daily {
			by_day[row.Day] = row
		}
		trend := make([]trendPoint, 0, 14)
		for offset := 13; offset >= 0; offset-- {
			day := time.Now().AddDate(0, 0, -offset).Format("2006-01-02")
			point := trendPoint{Day: day}
			if row := by_day[day]; row != nil {
				point.Downloads = row.Downloads
				point.Enables = row.Enables
			}
			trend = append(trend, point)
		}

		status := "active"
		if state := states[entry.ID]; state != nil {
			status = state.Status
		}

		items = append(items, fiber.Map{
			"id":               entry.ID,
			"name":             entry.Name,
			"version":          entry.Version,
			"status":           status,
			"downloads":        downloads,
			"enables":          enables,
			"favorites":        favorites,
			"reviewCount":      review_count,
			"rating":           rating,
			"ratingBreakdown":  distribution,
			"trend":            trend,
		})
	}

	return APIResult(c, fiber.StatusOK, "OK", fiber.Map{
		"game_id":   game.ID,
		"game_name": game.Name,
		"mods":      items,
	})
}

// modArchiveRootPrefix 仅在根目录缺少 mod.json、且所有条目共享同一个顶层目录时，
// 才返回需要剥离的包装目录前缀。
func modArchiveRootPrefix(entries []*zip.File) string {
	has_root_manifest := false
	roots := map[string]bool{}

	for _, entry := range entries {
		name := strings.Trim(strings.ReplaceAll(entry.Name, "\\", "/"), "/")
		if name == "" {
			continue
		}
		if strings.EqualFold(name, "mod.json") {
			has_root_manifest = true
		}
		if idx := strings.Index(name, "/"); idx >= 0 {
			roots[name[:idx]] = true
		}
	}

	if has_root_manifest || len(roots) != 1 {
		return ""
	}

	for root := range roots {
		return root + "/"
	}
	return ""
}
