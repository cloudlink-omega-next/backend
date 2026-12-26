package server

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudlink-omega/accounts/pkg/constants"
	"github.com/cloudlink-omega/backend/pkg/database"
	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/log"
)

// CML (CloudLink Mod Loader)
//
// 设计要点：
//   - 游戏包本身不打包 mod，磁盘上的 index.html / assets 不会被修改；
//   - 后端在返回游戏入口 HTML 时，于内存中注入 cml-loader.js；
//   - mod 存放在 <HOSTED_PATH>/mods/<gameId>/ 下，加载器进入游戏时按需拉取；
//   - 磁盘上的 mod 目录是模组市场的唯一数据源，index.json 只描述默认启用的 mod；
//   - 用户级启用状态保存在数据库中，未设置时回退到 index.json 的默认值。

//go:embed cml_loader.js
var cmlLoaderJS []byte

const (
	cmlLoaderURL  = "/hosted/extensions/cml-loader.js"
	cmlModsFolder = "mods"
	cmlLoaderAPI  = "1"
	cmlPublicDir  = "projects_public"
	cmlPrivateDir = "projects_private"
)

type cmlIndex struct {
	LoaderAPI string         `json:"loaderApi"`
	Mods      []cmlIndexItem `json:"mods"`
}

type cmlIndexItem struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// cmlCatalogEntry 描述磁盘上发现的一个 mod。
type cmlCatalogEntry struct {
	ID             string
	Manifest       map[string]any
	DefaultEnabled bool
	Permissions    []string
	Warnings       []string
}

// CMLLoader 返回内置的 mod 加载器脚本。
func (s *Server) CMLLoader(c *fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, "application/javascript; charset=utf-8")
	c.Set(fiber.HeaderCacheControl, "no-cache")
	return c.Send(cmlLoaderJS)
}

// CMLInject 拦截游戏入口 HTML，在内存中注入加载器脚本后返回。
// 其余静态资源原样透传给 static 处理器。
func (s *Server) CMLInject(c *fiber.Ctx) error {
	path := c.Path()

	var dir string
	switch {
	case strings.HasPrefix(path, "/hosted/"+cmlPublicDir+"/"):
		dir = cmlPublicDir
	case strings.HasPrefix(path, "/hosted/"+cmlPrivateDir+"/"):
		dir = cmlPrivateDir
		// 私有游戏与静态处理器保持一致的鉴权要求
		if !s.Authorization.ValidFromNormal(c) {
			return c.Next()
		}
	default:
		return c.Next()
	}

	rest := strings.TrimPrefix(path, "/hosted/"+dir+"/")
	rest = strings.TrimSuffix(rest, "/")
	if strings.HasSuffix(rest, "index.html") {
		rest = strings.TrimSuffix(strings.TrimSuffix(rest, "index.html"), "/")
	}

	// 仅拦截 <id> 或 <id>/index.html，且拒绝任何路径穿越
	if rest == "" || strings.Contains(rest, "/") || strings.Contains(rest, `\`) || rest == "." || rest == ".." {
		return c.Next()
	}

	file := filepath.Join(s.HostedPath, dir, rest, "index.html")
	html, err := os.ReadFile(file)
	if err != nil {
		return c.Next()
	}

	out, ok := cmlInject(string(html))
	if !ok {
		log.Warnf("[CML] no injection point found in %s", file)
	}

	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.SendString(out)
}

// cmlInject 把加载器 script 标签插入到打包器 runtime 之后。
func cmlInject(html string) (string, bool) {
	tag := `<script src="` + cmlLoaderURL + `"></script>`

	if at := strings.Index(html, "script.js"); at != -1 {
		if close := strings.Index(html[at:], "</script>"); close != -1 {
			pos := at + close + len("</script>")
			return html[:pos] + tag + html[pos:], true
		}
	}
	if at := strings.Index(html, "</body>"); at != -1 {
		return html[:at] + tag + html[at:], true
	}
	return html, false
}

// cmlCatalog 扫描某游戏的 mod 目录，并结合 index.json 计算默认启用状态。
// 磁盘上存在 mod.json 的目录都会被视为可安装 mod，即使没有写入 index.json。
func (s *Server) cmlCatalog(game_id string) []cmlCatalogEntry {
	base := filepath.Join(s.HostedPath, cmlModsFolder, game_id)

	defaults := make(map[string]bool)
	var indexed []string

	if raw, err := os.ReadFile(filepath.Join(base, "index.json")); err == nil {
		var index cmlIndex
		if err := json.Unmarshal(raw, &index); err != nil {
			log.Warnf("[CML] bad index.json for %s: %v", game_id, err)
		} else {
			for _, item := range index.Mods {
				if !cmlValidID(item.ID) {
					continue
				}
				defaults[item.ID] = item.Enabled
				indexed = append(indexed, item.ID)
			}
		}
	}

	dirs, err := os.ReadDir(base)
	if err != nil {
		return nil
	}

	available := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		if dir.IsDir() && cmlValidID(dir.Name()) {
			available[dir.Name()] = true
		}
	}

	// index.json 中的顺序优先，其余目录按名称排序补在后面
	ids := make([]string, 0, len(available))
	seen := make(map[string]bool, len(available))
	for _, id := range indexed {
		if available[id] && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}

	var rest []string
	for id := range available {
		if !seen[id] {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	ids = append(ids, rest...)

	entries := make([]cmlCatalogEntry, 0, len(ids))
	for _, id := range ids {
		raw, err := os.ReadFile(filepath.Join(base, id, "mod.json"))
		if err != nil {
			continue
		}

		var manifest map[string]any
		if err := json.Unmarshal(raw, &manifest); err != nil {
			log.Warnf("[CML] skip mod %s/%s: %v", game_id, id, err)
			continue
		}
		if _, ok := manifest["id"]; !ok {
			manifest["id"] = id
		}

		report := readModScanReport(filepath.Join(base, id))

		entries = append(entries, cmlCatalogEntry{
			ID:             id,
			Manifest:       manifest,
			DefaultEnabled: defaults[id],
			Permissions:    report.Permissions,
			Warnings:       report.Warnings,
		})
	}

	// 过滤已被管理员下架的 mod，市场与加载器都不再暴露它们。
	if s.DB != nil {
		if states, err := s.DB.GetModStates(game_id); err == nil && len(states) > 0 {
			filtered := entries[:0]
			for _, entry := range entries {
				if state, exists := states[entry.ID]; exists && state.Status == "removed" {
					continue
				}
				filtered = append(filtered, entry)
			}
			entries = filtered
		}
	}

	return entries
}

// cmlCurrentUserID 返回当前登录用户 ID，游客或未登录时返回空字符串。
func (s *Server) cmlCurrentUserID(c *fiber.Ctx) string {
	if !s.Authorization.ValidFromNormal(c) {
		return ""
	}
	claims := s.Authorization.GetNormalClaims(c)
	if claims == nil {
		return ""
	}
	return claims.ULID
}

// cmlGameForAPI 校验游戏 ID 并返回已上架的游戏；出错时直接写入响应。
func (s *Server) cmlGameForAPI(c *fiber.Ctx) (*types.DeveloperGame, bool) {
	id := c.Params("id")
	if !cmlValidID(id) {
		c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid game id"})
		return nil, false
	}
	if s.DB == nil {
		c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"error": "database unavailable"})
		return nil, false
	}

	game := s.DB.GetGame(id)
	if game == nil || !game.State.Read(constants.GAME_IS_ACTIVE) {
		c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "game not found"})
		return nil, false
	}
	return game, true
}

// CMLModList 返回当前访客进入游戏时应加载的 mod 清单。
// 登录用户使用其个人启用状态，游客使用 index.json 的默认启用集合。
func (s *Server) CMLModList(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil
	}

	settings := map[string]bool{}
	configs := map[string]string{}
	if user_id := s.cmlCurrentUserID(c); user_id != "" {
		if values, err := s.DB.GetUserModSettings(user_id, game.ID); err == nil {
			settings = values
		} else {
			log.Warnf("[CML] failed to load mod settings for %s/%s: %v", user_id, game.ID, err)
		}
		if values, err := s.DB.GetUserModConfigs(user_id, game.ID); err == nil {
			configs = values
		}
	}

	mods := make([]fiber.Map, 0)
	for _, entry := range s.cmlCatalog(game.ID) {
		enabled := entry.DefaultEnabled
		if value, exists := settings[entry.ID]; exists {
			enabled = value
		}
		if !enabled {
			continue
		}

		manifest := entry.Manifest
		manifest["enabled"] = true
		manifest["baseUrl"] = "/hosted/mods/" + game.ID + "/" + entry.ID + "/"
		manifest["settingsValues"] = cmlParseModConfig(configs[entry.ID])
		mods = append(mods, manifest)
	}

	sort.SliceStable(mods, func(i, j int) bool {
		return cmlOrder(mods[i]) < cmlOrder(mods[j])
	})

	return c.JSON(fiber.Map{"loaderApi": cmlLoaderAPI, "gameId": game.ID, "mods": mods})
}

// ModDownload 把某个 mod 目录打包为 zip 返回，供玩家下载到本地查看。
func (s *Server) ModDownload(c *fiber.Ctx) error {
	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil
	}

	mod_id := c.Params("mod")
	if !cmlValidID(mod_id) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid mod id"})
	}

	dir := filepath.Join(s.HostedPath, cmlModsFolder, game.ID, mod_id)
	if info, err := os.Stat(filepath.Join(dir, "mod.json")); err != nil || info.IsDir() {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "mod not found"})
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	walk_err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}

		// 跳过 gzip 预压缩副本与隐藏文件，保证下载包干净可读。
		base := entry.Name()
		if strings.HasSuffix(strings.ToLower(base), ".fiber.gz") || strings.HasPrefix(base, ".") {
			return nil
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}

		// 版本存档目录不随当前版本下载包分发。
		rel_slash := filepath.ToSlash(rel)
		if rel_slash == "_versions" || strings.HasPrefix(rel_slash, "_versions/") {
			return nil
		}

		writer, err := zw.Create(rel_slash)
		if err != nil {
			return err
		}

		file, err := os.Open(path)
		if err != nil {
			return err
		}

		_, err = io.Copy(writer, file)
		file.Close()
		return err
	})
	close_err := zw.Close()
	if walk_err != nil || close_err != nil {
		log.Warnf("[CML] failed to package mod %s/%s: %v %v", game.ID, mod_id, walk_err, close_err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to package mod"})
	}

	c.Set(fiber.HeaderContentType, "application/zip")
	c.Set(fiber.HeaderContentDisposition, `attachment; filename="`+game.ID+"-"+mod_id+`.zip"`)
	c.Set(fiber.HeaderCacheControl, "no-store")

	// 下载计数用于市场展示，失败不影响下载本身。
	if err := s.DB.IncrementModDownload(game.ID, mod_id); err != nil {
		log.Warnf("[CML] failed to record download %s/%s: %v", game.ID, mod_id, err)
	}

	return c.Send(buf.Bytes())
}

// ModMarketList 返回某游戏模组市场的完整清单（含未默认启用的 mod）。
func (s *Server) ModMarketList(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	settings := map[string]bool{}
	configs := map[string]string{}
	if user_id != "" {
		if values, err := s.DB.GetUserModSettings(user_id, game.ID); err == nil {
			settings = values
		}
		if values, err := s.DB.GetUserModConfigs(user_id, game.ID); err == nil {
			configs = values
		}
	}

	entries := s.cmlCatalog(game.ID)
	stats, stat_err := s.DB.GetModStats(game.ID)
	if stat_err != nil {
		log.Warnf("[CML] failed to load mod stats for %s: %v", game.ID, stat_err)
		stats = map[string]*types.ModStat{}
	}
	reviews, review_err := s.DB.GetModReviewSummary(game.ID)
	if review_err != nil {
		log.Warnf("[CML] failed to load mod reviews for %s: %v", game.ID, review_err)
		reviews = map[string]*database.ModReviewSummary{}
	}

	mods := make([]fiber.Map, 0, len(entries))
	for _, entry := range entries {
		enabled := entry.DefaultEnabled
		if value, exists := settings[entry.ID]; exists {
			enabled = value
		}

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

		mods = append(mods, fiber.Map{
			"id":             entry.ID,
			"name":           cmlManifestString(entry.Manifest, "name", entry.ID),
			"description":    cmlManifestString(entry.Manifest, "description", ""),
			"author":         cmlManifestString(entry.Manifest, "author", ""),
			"version":        cmlManifestString(entry.Manifest, "version", ""),
			"order":          cmlOrder(entry.Manifest),
			"defaultEnabled": entry.DefaultEnabled,
			"enabled":        enabled,
			"baseUrl":        "/hosted/mods/" + game.ID + "/" + entry.ID + "/",
			"settingsSchema": entry.Manifest["settings"],
			"settingsValues": cmlParseModConfig(configs[entry.ID]),
			"permissions":    entry.Permissions,
			"warnings":       entry.Warnings,
			"downloads":      downloads,
			"enables":        enables,
			"reviewCount":    review_count,
			"rating":         rating,
		})
	}

	sort.SliceStable(mods, func(i, j int) bool {
		return cmlOrder(mods[i]) < cmlOrder(mods[j])
	})

	return c.JSON(fiber.Map{
		"gameId":   game.ID,
		"gameName": game.Name,
		"loggedIn": user_id != "",
		"mods":     mods,
	})
}

// ModEnable 为当前用户启用指定 mod。
func (s *Server) ModEnable(c *fiber.Ctx) error {
	return s.modSetEnabled(c, true)
}

// ModDisable 为当前用户禁用指定 mod。
func (s *Server) ModDisable(c *fiber.Ctx) error {
	return s.modSetEnabled(c, false)
}

func (s *Server) modSetEnabled(c *fiber.Ctx, enabled bool) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	mod_id := c.Params("mod")
	if !cmlValidID(mod_id) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid mod id"})
	}

	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	found := false
	for _, entry := range s.cmlCatalog(game.ID) {
		if entry.ID == mod_id {
			found = true
			break
		}
	}
	if !found {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "mod not found"})
	}

	if err := s.DB.SetUserModSetting(user_id, game.ID, mod_id, enabled); err != nil {
		log.Errorf("[CML] failed to save mod setting %s/%s/%s: %v", user_id, game.ID, mod_id, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to save setting"})
	}

	// 仅统计启用行为，禁用不计入使用量。
	if enabled {
		if err := s.DB.IncrementModEnable(game.ID, mod_id); err != nil {
			log.Warnf("[CML] failed to record enable %s/%s: %v", game.ID, mod_id, err)
		}
	}

	return c.JSON(fiber.Map{"ok": true, "id": mod_id, "enabled": enabled})
}

// ModSaveSettings 保存当前用户对某个 mod 的配置项。
// 只会写入 mod.json 中 settings 声明过的键，并按声明类型校验。
func (s *Server) ModSaveSettings(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	mod_id := c.Params("mod")
	if !cmlValidID(mod_id) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid mod id"})
	}

	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	var manifest map[string]any
	default_enabled := false
	found := false
	for _, entry := range s.cmlCatalog(game.ID) {
		if entry.ID == mod_id {
			manifest = entry.Manifest
			default_enabled = entry.DefaultEnabled
			found = true
			break
		}
	}
	if !found {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "mod not found"})
	}

	var payload struct {
		Settings map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(c.Body(), &payload); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid json body"})
	}
	if payload.Settings == nil {
		payload.Settings = map[string]any{}
	}
	if err := cmlValidateModSettings(manifest, payload.Settings); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": err.Error()})
	}

	raw, err := json.Marshal(payload.Settings)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to encode settings"})
	}
	if err := s.DB.SetUserModConfig(user_id, game.ID, mod_id, string(raw), default_enabled); err != nil {
		log.Errorf("[CML] failed to save mod config %s/%s/%s: %v", user_id, game.ID, mod_id, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to save settings"})
	}

	return c.JSON(fiber.Map{"ok": true, "id": mod_id, "settings": payload.Settings})
}

// cmlParseModConfig 把数据库中的设置 JSON 解析为对象，损坏时回退为空对象。
func cmlParseModConfig(raw string) map[string]any {
	values := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return values
	}
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return map[string]any{}
	}
	return values
}

// cmlValidateModSettings 按 mod.json 的 settings 声明确认键名与类型。
func cmlValidateModSettings(manifest map[string]any, values map[string]any) error {
	schema, ok := manifest["settings"].([]any)
	if !ok || len(schema) == 0 {
		return fmt.Errorf("this mod does not declare any settings")
	}
	if len(values) > 50 {
		return fmt.Errorf("too many settings")
	}

	allowed := map[string]string{}
	for _, item := range schema {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, _ := entry["id"].(string)
		if key == "" {
			continue
		}
		typ, _ := entry["type"].(string)
		allowed[key] = typ
	}

	for key, value := range values {
		typ, exists := allowed[key]
		if !exists {
			return fmt.Errorf("unknown setting: %s", key)
		}
		switch typ {
		case "boolean":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("setting %s must be a boolean", key)
			}
		case "number":
			if _, ok := value.(float64); !ok {
				return fmt.Errorf("setting %s must be a number", key)
			}
		case "string":
			if _, ok := value.(string); !ok {
				return fmt.Errorf("setting %s must be a string", key)
			}
		}
	}
	return nil
}

func cmlValidID(id string) bool {
	return id != "" && id != "." && id != ".." &&
		!strings.Contains(id, "/") && !strings.Contains(id, `\`)
}

func cmlOrder(m map[string]any) float64 {
	if v, ok := m["order"].(float64); ok {
		return v
	}
	return 0
}

func cmlManifestString(m map[string]any, key string, fallback string) string {
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	return fallback
}
