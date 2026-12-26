package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudlink-omega/backend/pkg/mods"
	"github.com/cloudlink-omega/storage/pkg/common"
	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/log"
	"github.com/oklog/ulid/v2"
)

// modReportReasons 是允许的举报原因白名单。
var modReportReasons = map[string]bool{
	"spam":          true,
	"malware":       true,
	"inappropriate": true,
	"broken":        true,
	"copyright":     true,
	"other":         true,
}

// modDisplayName 读取模组显示名，读取失败时回退为 mod ID。
func (s *Server) modDisplayName(game_id string, mod_id string) string {
	raw, err := os.ReadFile(filepath.Join(s.HostedPath, cmlModsFolder, game_id, mod_id, "mod.json"))
	if err != nil {
		return mod_id
	}
	var manifest map[string]any
	if json.Unmarshal(raw, &manifest) != nil {
		return mod_id
	}
	return cmlManifestString(manifest, "name", mod_id)
}

// ModFavoriteToggle 切换当前用户对某个 mod 的收藏状态。
// POST /api/v1/games/:id/mods/:mod/favorite
func (s *Server) ModFavoriteToggle(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	favorited, err := s.DB.IsModFavorited(user_id, game.ID, entry.ID)
	if err != nil {
		log.Errorf("[CML] failed to read favorite %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update favorite"})
	}

	if favorited {
		if err := s.DB.RemoveModFavorite(user_id, game.ID, entry.ID); err != nil {
			log.Errorf("[CML] failed to remove favorite %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update favorite"})
		}
	} else if err := s.DB.AddModFavorite(user_id, game.ID, entry.ID); err != nil {
		log.Errorf("[CML] failed to add favorite %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update favorite"})
	}

	count, _ := s.DB.CountModFavorites(game.ID, entry.ID)
	return c.JSON(fiber.Map{"ok": true, "favorited": !favorited, "count": count})
}

// ModFavoriteDelete 取消当前用户对某个 mod 的收藏。
// DELETE /api/v1/games/:id/mods/:mod/favorite
func (s *Server) ModFavoriteDelete(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	if err := s.DB.RemoveModFavorite(user_id, game.ID, entry.ID); err != nil {
		log.Errorf("[CML] failed to remove favorite %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update favorite"})
	}

	count, _ := s.DB.CountModFavorites(game.ID, entry.ID)
	return c.JSON(fiber.Map{"ok": true, "favorited": false, "count": count})
}

// ModVersions 返回某个 mod 的历史版本列表与当前版本。
// GET /api/v1/games/:id/mods/:mod/versions
func (s *Server) ModVersions(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	current := cmlManifestString(entry.Manifest, "version", "")
	items := make([]fiber.Map, 0)
	for _, version := range mods.ReadVersions(s.HostedPath, game.ID, entry.ID) {
		items = append(items, fiber.Map{
			"version":    version.Version,
			"uploadedAt": version.UploadedAt,
			"current":    version.Version == current,
		})
	}

	return c.JSON(fiber.Map{"ok": true, "current": current, "versions": items})
}

// ModVersionDownload 下载某个 mod 的指定历史版本。
// GET /api/v1/games/:id/mods/:mod/versions/:version/download
func (s *Server) ModVersionDownload(c *fiber.Ctx) error {
	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	safe := mods.SafeVersion(c.Params("version"))
	dir := filepath.Join(mods.VersionsDir(s.HostedPath, game.ID, entry.ID), safe)
	if info, err := os.Stat(filepath.Join(dir, "mod.json")); err != nil || info.IsDir() {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "version not found"})
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	walk_err := filepath.WalkDir(dir, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if item.IsDir() {
			return nil
		}
		if strings.HasPrefix(item.Name(), ".") {
			return nil
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}

		writer, err := zw.Create(filepath.ToSlash(rel))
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
		log.Warnf("[CML] failed to package version %s/%s@%s: %v %v", game.ID, entry.ID, safe, walk_err, close_err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to package version"})
	}

	c.Set(fiber.HeaderContentType, "application/zip")
	c.Set(fiber.HeaderContentDisposition, `attachment; filename="`+game.ID+"-"+entry.ID+"-"+safe+`.zip"`)
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Send(buf.Bytes())
}

// ModReportSubmit 允许登录用户举报某个 mod。
// POST /api/v1/games/:id/mods/:mod/report
func (s *Server) ModReportSubmit(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	var payload struct {
		Reason  string `json:"reason"`
		Details string `json:"details"`
	}
	if err := json.Unmarshal(c.Body(), &payload); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid json body"})
	}

	reason := strings.TrimSpace(payload.Reason)
	if !modReportReasons[reason] {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid report reason"})
	}

	details := strings.TrimSpace(payload.Details)
	if utf8.RuneCountInString(details) > 1000 {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "details are too long (max 1000 characters)"})
	}

	// 同一用户对同一 mod 只能有一条待处理举报，避免刷屏。
	var pending int64
	if err := s.DB.DB.Model(&types.ModReport{}).
		Where("reporter_id = ? AND game_id = ? AND mod_id = ? AND status = ?", user_id, game.ID, entry.ID, "pending").
		Count(&pending).Error; err != nil {
		log.Errorf("[CML] failed to check pending report: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to submit report"})
	}
	if pending > 0 {
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{"error": "you already have a pending report for this mod"})
	}

	row := &types.ModReport{
		ID:         ulid.Make().String(),
		ReporterID: user_id,
		GameID:     game.ID,
		ModID:      entry.ID,
		Reason:     reason,
		Details:    details,
		Status:     "pending",
	}
	if err := s.DB.CreateModReport(row); err != nil {
		log.Errorf("[CML] failed to save report %s/%s: %v", game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to submit report"})
	}

	s.notifyGameDeveloper(game, "mod_report",
		"Mod \""+s.modDisplayName(game.ID, entry.ID)+"\" was reported. Reason: "+reason+".")

	return c.JSON(fiber.Map{"ok": true, "id": row.ID})
}

// adminModReportItem 是管理员举报列表中的一行。
type adminModReportItem struct {
	ID         string    `json:"id"`
	GameID     string    `json:"game_id"`
	GameName   string    `json:"game_name"`
	ModID      string    `json:"mod_id"`
	ModName    string    `json:"mod_name"`
	Reporter   string    `json:"reporter"`
	Reason     string    `json:"reason"`
	Details    string    `json:"details"`
	Status     string    `json:"status"`
	Resolution string    `json:"resolution"`
	CreatedAt  time.Time `json:"created_at"`
}

// favoriteModItem 是「我的收藏」页面中的单个 mod 条目。
type favoriteModItem struct {
	GameID         string
	ModID          string
	Name           string
	Description    string
	Author         string
	Version        string
	Warnings       []string
	HasWarnings    bool
	Removed        bool
	Unavailable    bool
	RemoveReason   string
	DownloadURL    string
	MarketURL      string
}

// favoriteGameGroup 把同一游戏下的收藏 mod 聚合展示。
type favoriteGameGroup struct {
	GameID    string
	GameName  string
	Thumbnail string
	Mods      []*favoriteModItem
}

// readModManifest 直接读取磁盘上的 mod.json，用于展示已下架的收藏项。
func (s *Server) readModManifest(game_id string, mod_id string) map[string]any {
	raw, err := os.ReadFile(filepath.Join(s.HostedPath, cmlModsFolder, game_id, mod_id, "mod.json"))
	if err != nil {
		return nil
	}
	var manifest map[string]any
	if json.Unmarshal(raw, &manifest) != nil {
		return nil
	}
	return manifest
}

// ModFavoritesPage 渲染当前用户收藏的模组列表。
// GET /mods/favorites
func (s *Server) ModFavoritesPage(c *fiber.Ctx) error {
	if !s.Authorization.ValidFromNormal(c) {
		return c.Redirect("/accounts/login?redirect=/mods/favorites")
	}

	claims := s.Authorization.GetNormalClaims(c)
	if claims == nil {
		return c.Redirect("/accounts/login?redirect=/mods/favorites")
	}

	avatarURL := "/assets/static/img/ui/placeholder_user.png"
	if user, err := s.Accounts.DB.GetUser(claims.ULID); err == nil && user != nil && user.Avatar != nil {
		avatarURL = user.Avatar.Link
	}

	groups := make([]*favoriteGameGroup, 0)
	group_index := map[string]*favoriteGameGroup{}
	total := 0

	rows, err := s.DB.ListModFavorites(claims.ULID)
	if err != nil {
		log.Errorf("[CML] failed to list favorites for %s: %v", claims.ULID, err)
		rows = nil
	}

	// 缓存每个游戏的目录与治理状态，避免重复读取磁盘。
	catalog_cache := map[string]map[string]cmlCatalogEntry{}
	state_cache := map[string]map[string]*types.ModState{}

	for _, row := range rows {
		game := s.DB.GetGame(row.GameID)
		if game == nil {
			continue
		}

		group, exists := group_index[game.ID]
		if !exists {
			thumbnail := ""
			if game.Thumbnail != nil {
				thumbnail = game.Thumbnail.Link
			}
			group = &favoriteGameGroup{
				GameID:    game.ID,
				GameName:  game.Name,
				Thumbnail: thumbnail,
				Mods:      make([]*favoriteModItem, 0),
			}
			group_index[game.ID] = group
			groups = append(groups, group)
		}

		catalog, ok := catalog_cache[game.ID]
		if !ok {
			catalog = map[string]cmlCatalogEntry{}
			for _, entry := range s.cmlCatalog(game.ID) {
				catalog[entry.ID] = entry
			}
			catalog_cache[game.ID] = catalog
		}
		states, ok := state_cache[game.ID]
		if !ok {
			values, state_err := s.DB.GetModStates(game.ID)
			if state_err != nil {
				log.Warnf("[CML] failed to load mod states for %s: %v", game.ID, state_err)
				values = map[string]*types.ModState{}
			}
			states = values
			state_cache[game.ID] = states
		}

		item := &favoriteModItem{
			GameID:   game.ID,
			ModID:    row.ModID,
			Name:     row.ModID,
			MarketURL: "/mods/" + game.ID,
			DownloadURL: "/api/v1/games/" + game.ID + "/mods/" + row.ModID + "/download",
		}

		if entry, active := catalog[row.ModID]; active {
			item.Name = cmlManifestString(entry.Manifest, "name", entry.ID)
			item.Description = cmlManifestString(entry.Manifest, "description", "")
			item.Author = cmlManifestString(entry.Manifest, "author", "")
			item.Version = cmlManifestString(entry.Manifest, "version", "")
			item.Warnings = entry.Warnings
			item.HasWarnings = len(entry.Warnings) > 0
		} else {
			// 不在目录中：可能是被下架或已删除。
			if manifest := s.readModManifest(game.ID, row.ModID); manifest != nil {
				item.Name = cmlManifestString(manifest, "name", row.ModID)
				item.Description = cmlManifestString(manifest, "description", "")
				item.Author = cmlManifestString(manifest, "author", "")
				item.Version = cmlManifestString(manifest, "version", "")
			}
			if state := states[row.ModID]; state != nil && state.Status == "removed" {
				item.Removed = true
				item.RemoveReason = state.Reason
			} else {
				item.Unavailable = true
			}
			item.DownloadURL = ""
		}

		group.Mods = append(group.Mods, item)
		total++
	}

	data := map[string]any{
		"BaseURL":    s.ServerURL,
		"ServerName": s.ServerName,
		"Title":      "My Favorites",
		"LoggedIn":   true,
		"Username":   claims.Username,
		"AvatarURL":  avatarURL,
		"IsAdmin":    s.IsAdmin(c),
		"Groups":     groups,
		"Total":      total,
	}

	c.Context().SetContentType("text/html; charset=utf-8")
	return c.Render("views/mods_favorites", data, "views/layouts/default")
}

// AdminModReports 返回模组举报列表。
// GET /api/v1/admin/mods/reports?status=pending
func (s *Server) AdminModReports(c *fiber.Ctx) error {
	if !s.IsAdmin(c) {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "forbidden"})
	}

	status := strings.TrimSpace(c.Query("status"))
	if status != "" && status != "pending" && status != "resolved" && status != "dismissed" {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid status"})
	}

	rows, err := s.DB.ListModReports(status, 200)
	if err != nil {
		log.Errorf("[CML] failed to list mod reports: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load reports"})
	}

	items := make([]*adminModReportItem, 0, len(rows))
	for _, row := range rows {
		item := &adminModReportItem{
			ID:         row.ID,
			GameID:     row.GameID,
			ModID:      row.ModID,
			Reason:     row.Reason,
			Details:    row.Details,
			Status:     row.Status,
			Resolution: row.Resolution,
			CreatedAt:  row.CreatedAt,
		}
		if row.Game != nil {
			item.GameName = row.Game.Name
		}
		if row.Reporter != nil {
			item.Reporter = row.Reporter.Username
		}
		item.ModName = s.modDisplayName(row.GameID, row.ModID)
		items = append(items, item)
	}

	return c.JSON(fiber.Map{"ok": true, "reports": items})
}

// AdminModReportResolve 处理一条举报：下架或驳回。
// POST /api/v1/admin/mods/reports/:report/resolve  { "action": "remove" | "dismiss" }
func (s *Server) AdminModReportResolve(c *fiber.Ctx) error {
	claims := s.Authorization.GetNormalClaims(c)
	if !s.IsAdmin(c) || claims == nil {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "forbidden"})
	}

	report, err := s.DB.GetModReport(c.Params("report"))
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load report"})
	}
	if report == nil {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "report not found"})
	}

	var payload struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(c.Body(), &payload); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid json body"})
	}

	name := s.modDisplayName(report.GameID, report.ModID)
	game := s.DB.GetGame(report.GameID)

	switch payload.Action {
	case "remove":
		reason := strings.TrimSpace(payload.Reason)
		if reason == "" {
			reason = "Removed after moderation review."
		}
		if err := s.DB.SetModState(report.GameID, report.ModID, "removed", reason); err != nil {
			log.Errorf("[CML] failed to remove mod %s/%s: %v", report.GameID, report.ModID, err)
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to remove mod"})
		}
		if err := s.DB.UpdateModReport(report.ID, "resolved", "removed"); err != nil {
			log.Warnf("[CML] failed to update report %s: %v", report.ID, err)
		}
		if game != nil {
			s.notifyGameDeveloper(game, "mod_removed", "Mod \""+name+"\" was removed by an administrator: "+reason)
		}
		s.notifyUser(report.ReporterID, "mod_report_result", "Thanks for your report. Mod \""+name+"\" has been removed.")
	case "dismiss":
		if err := s.DB.UpdateModReport(report.ID, "dismissed", "kept"); err != nil {
			log.Errorf("[CML] failed to dismiss report %s: %v", report.ID, err)
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update report"})
		}
		s.notifyUser(report.ReporterID, "mod_report_result", "Your report about mod \""+name+"\" was reviewed and dismissed.")
	default:
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid action"})
	}

	common.LogEvent(s.DB.DB, &types.UserEvent{
		UserID:     claims.ULID,
		EventID:    "mod_moderated",
		Details:    "Moderation action " + payload.Action + " on mod " + report.ModID + " (" + report.GameID + ")",
		Successful: true,
	})

	return c.JSON(fiber.Map{"ok": true, "id": report.ID, "action": payload.Action})
}

// AdminModRestore 恢复一个被下架的 mod。
// POST /api/v1/admin/mods/:id/:mod/restore
func (s *Server) AdminModRestore(c *fiber.Ctx) error {
	claims := s.Authorization.GetNormalClaims(c)
	if !s.IsAdmin(c) || claims == nil {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "forbidden"})
	}

	game_id := c.Params("id")
	mod_id := c.Params("mod")
	if !cmlValidID(game_id) || !cmlValidID(mod_id) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid id"})
	}

	if err := s.DB.SetModState(game_id, mod_id, "active", ""); err != nil {
		log.Errorf("[CML] failed to restore mod %s/%s: %v", game_id, mod_id, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to restore mod"})
	}

	if game := s.DB.GetGame(game_id); game != nil {
		s.notifyGameDeveloper(game, "mod_restored", "Mod \""+s.modDisplayName(game_id, mod_id)+"\" was restored by an administrator.")
	}

	common.LogEvent(s.DB.DB, &types.UserEvent{
		UserID:     claims.ULID,
		EventID:    "mod_moderated",
		Details:    "Restored mod " + mod_id + " (" + game_id + ")",
		Successful: true,
	})

	return c.JSON(fiber.Map{"ok": true, "id": mod_id, "status": "active"})
}

// AdminRemovedMods 返回所有已下架的 mod，供管理员恢复。
// GET /api/v1/admin/mods/removed
func (s *Server) AdminRemovedMods(c *fiber.Ctx) error {
	if !s.IsAdmin(c) {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "forbidden"})
	}

	rows, err := s.DB.ListRemovedMods()
	if err != nil {
		log.Errorf("[CML] failed to list removed mods: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load removed mods"})
	}

	items := make([]fiber.Map, 0, len(rows))
	for _, row := range rows {
		game_name := row.GameID
		if game := s.DB.GetGame(row.GameID); game != nil {
			game_name = game.Name
		}
		items = append(items, fiber.Map{
			"game_id":    row.GameID,
			"game_name":  game_name,
			"mod_id":     row.ModID,
			"mod_name":   s.modDisplayName(row.GameID, row.ModID),
			"reason":     row.Reason,
			"updated_at": row.UpdatedAt,
		})
	}

	return c.JSON(fiber.Map{"ok": true, "mods": items})
}
