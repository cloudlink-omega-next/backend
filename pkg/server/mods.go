package server

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudlink-omega/accounts/pkg/constants"
	"github.com/cloudlink-omega/backend/pkg/database"
	cmlmods "github.com/cloudlink-omega/backend/pkg/mods"
	"github.com/cloudlink-omega/storage/pkg/common"
	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/log"
)

const (
	// modMarketGamePageSize 是模组市场首页每页展示的游戏数量。
	modMarketGamePageSize = 12
	// modMarketModPageSize 是单个游戏模组列表每页展示的模组数量。
	modMarketModPageSize = 10
)

// modMarketGame 是模组市场首页中的游戏条目。
type modMarketGame struct {
	ID          string
	Name        string
	Developer   string
	Thumbnail   string
	ModCount    int
	Downloads   int64
	Rating      string
	ReviewCount int64
	CreatedAt   time.Time
}

// modMarketEntry 是某个游戏模组市场中的单个 mod 条目。
type modMarketEntry struct {
	ID             string
	Name           string
	Description    string
	Author         string
	Version        string
	Order          float64
	DefaultEnabled bool
	Enabled        bool
	HasSettings    bool
	Settings       []*modSettingField
	Downloads      int64
	Enables        int64
	Rating         string
	ReviewCount    int64
	Permissions    []string
	Warnings       []string
	HasWarnings    bool
	Versions       []modVersionView
	Favorited      bool
	FavoriteCount  int64
}

// modVersionView 是模组市场页面中可下载的一个历史版本。
type modVersionView struct {
	Version     string
	DownloadURL string
}

// modSettingField 是模组市场页面中可编辑的一项设置。
type modSettingField struct {
	Key     string
	Type    string
	Label   string
	Hint    string
	Text    string
	Checked bool
}

// modScanFileNames 与上传时写入的安全扫描报告文件名保持一致。
var modScanFileNames = ".cml-scan.json"

// cmlScanReport 是安全扫描结果的落盘结构。
type cmlScanReport struct {
	Warnings    []string  `json:"warnings"`
	Permissions []string  `json:"permissions"`
	ScannedAt   time.Time `json:"scanned_at"`
}

// readModScanReport 读取磁盘上 mod 的安全扫描报告，缺失时返回空报告。
func readModScanReport(dir string) *cmlScanReport {
	report := &cmlScanReport{}
	raw, err := os.ReadFile(filepath.Join(dir, modScanFileNames))
	if err != nil {
		return report
	}
	if err := json.Unmarshal(raw, report); err != nil {
		return &cmlScanReport{}
	}
	return report
}

// cmlModSettingFields 把 mod.json 的 settings 声明转换为页面可渲染的字段列表。
// 已保存的值优先于声明中的 default。
func cmlModSettingFields(manifest map[string]any, saved map[string]any) []*modSettingField {
	raw, ok := manifest["settings"].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}

	fields := make([]*modSettingField, 0, len(raw))
	for _, item := range raw {
		spec, ok := item.(map[string]any)
		if !ok {
			continue
		}

		key, _ := spec["id"].(string)
		if key == "" {
			continue
		}

		typ, _ := spec["type"].(string)
		switch typ {
		case "boolean", "number", "string":
		default:
			typ = "string"
		}

		label, _ := spec["label"].(string)
		if label == "" {
			label = key
		}
		hint, _ := spec["description"].(string)

		value := spec["default"]
		if v, exists := saved[key]; exists {
			value = v
		}

		field := &modSettingField{Key: key, Type: typ, Label: label, Hint: hint}
		switch typ {
		case "boolean":
			if b, ok := value.(bool); ok {
				field.Checked = b
			}
		case "number":
			switch n := value.(type) {
			case float64:
				field.Text = strconv.FormatFloat(n, 'f', -1, 64)
			case int:
				field.Text = strconv.Itoa(n)
			case string:
				field.Text = n
			}
		default:
			if s, ok := value.(string); ok {
				field.Text = s
			} else if value != nil {
				field.Text = fmt.Sprint(value)
			}
		}

		fields = append(fields, field)
	}

	if len(fields) == 0 {
		return nil
	}
	return fields
}

// modFormatRating 把平均分格式化为一位小数，无评分时返回空字符串。
func modFormatRating(value float64) string {
	if value <= 0 {
		return ""
	}
	return strconv.FormatFloat(value, 'f', 1, 64)
}

// modPageURL 构造保留查询条件的翻页 / 排序链接。
func modPageURL(base string, q string, sort_by string, page int) string {
	values := url.Values{}
	if q != "" {
		values.Set("q", q)
	}
	if sort_by != "" {
		values.Set("sort", sort_by)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	if encoded := values.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

// modPageURLFav 在翻页链接上保留「只看收藏」筛选。
func modPageURLFav(base string, q string, sort_by string, page int, fav bool) string {
	link := modPageURL(base, q, sort_by, page)
	if !fav {
		return link
	}
	if strings.Contains(link, "?") {
		return link + "&fav=1"
	}
	return link + "?fav=1"
}

// modPageWindow 根据总数与当前页计算实际页码、总页数与起始下标。
func modPageWindow(total int, page int, size int) (int, int, int) {
	total_pages := (total + size - 1) / size
	if total_pages < 1 {
		total_pages = 1
	}
	if page > total_pages {
		page = total_pages
	}
	if page < 1 {
		page = 1
	}
	return page, total_pages, (page - 1) * size
}

// modClampQuery 读取并裁剪搜索词。
func modClampQuery(raw string) string {
	q := strings.TrimSpace(raw)
	if utf8.RuneCountInString(q) > 64 {
		q = string([]rune(q)[:64])
	}
	return q
}

// ModMarket 渲染模组市场首页，列出所有存放了 mod 的游戏。
func (s *Server) ModMarket(c *fiber.Ctx) error {
	loggedIn := s.Authorization.ValidFromNormal(c)
	username := ""
	avatarURL := "/assets/static/img/ui/placeholder_user.png"
	if loggedIn {
		if claims := s.Authorization.GetNormalClaims(c); claims != nil {
			username = claims.Username
			if user, err := s.Accounts.DB.GetUser(claims.ULID); err == nil && user != nil && user.Avatar != nil {
				avatarURL = user.Avatar.Link
			}
		}
	}

	q := modClampQuery(c.Query("q"))
	sort_by := c.Query("sort")
	switch sort_by {
	case "mods", "newest", "downloads":
	default:
		sort_by = "name"
	}

	games := make([]*modMarketGame, 0)
	if s.DB != nil {
		dirs, err := os.ReadDir(filepath.Join(s.HostedPath, cmlModsFolder))
		if err == nil {
			for _, dir := range dirs {
				if !dir.IsDir() || !cmlValidID(dir.Name()) {
					continue
				}

				entries := s.cmlCatalog(dir.Name())
				if len(entries) == 0 {
					continue
				}

				game := s.DB.GetGame(dir.Name())
				if game == nil || !game.State.Read(constants.GAME_IS_ACTIVE) {
					continue
				}

				thumbnail := ""
				if game.Thumbnail != nil {
					thumbnail = game.Thumbnail.Link
				}

				// 汇总该游戏下所有 mod 的下载量与评分，用于市场卡片展示。
				var downloads int64
				if stats, err := s.DB.GetModStats(game.ID); err == nil {
					for _, stat := range stats {
						downloads += stat.Downloads
					}
				}
				var rating_sum float64
				var review_count int64
				if summary, err := s.DB.GetModReviewSummary(game.ID); err == nil {
					for _, item := range summary {
						rating_sum += item.Average * float64(item.Count)
						review_count += item.Count
					}
				}
				rating := ""
				if review_count > 0 {
					rating = modFormatRating(rating_sum / float64(review_count))
				}

				games = append(games, &modMarketGame{
					ID:          game.ID,
					Name:        game.Name,
					Developer:   game.Developer.Name,
					Thumbnail:   thumbnail,
					ModCount:    len(entries),
					Downloads:   downloads,
					Rating:      rating,
					ReviewCount: review_count,
					CreatedAt:   game.CreatedAt,
				})
			}
		}
	}

	// 关键词过滤：匹配游戏名称、开发者与游戏 ID。
	if q != "" {
		needle := strings.ToLower(q)
		filtered := make([]*modMarketGame, 0, len(games))
		for _, game := range games {
			if strings.Contains(strings.ToLower(game.Name), needle) ||
				strings.Contains(strings.ToLower(game.Developer), needle) ||
				strings.Contains(strings.ToLower(game.ID), needle) {
				filtered = append(filtered, game)
			}
		}
		games = filtered
	}

	switch sort_by {
	case "mods":
		sort.SliceStable(games, func(i, j int) bool {
			if games[i].ModCount == games[j].ModCount {
				return games[i].Name < games[j].Name
			}
			return games[i].ModCount > games[j].ModCount
		})
	case "newest":
		sort.SliceStable(games, func(i, j int) bool {
			if games[i].CreatedAt.Equal(games[j].CreatedAt) {
				return games[i].Name < games[j].Name
			}
			return games[i].CreatedAt.After(games[j].CreatedAt)
		})
	case "downloads":
		sort.SliceStable(games, func(i, j int) bool {
			if games[i].Downloads == games[j].Downloads {
				return games[i].Name < games[j].Name
			}
			return games[i].Downloads > games[j].Downloads
		})
	default:
		sort.SliceStable(games, func(i, j int) bool {
			return games[i].Name < games[j].Name
		})
	}

	page, _ := strconv.Atoi(c.Query("page"))
	page, total_pages, offset := modPageWindow(len(games), page, modMarketGamePageSize)
	visible := games
	if offset < len(games) {
		end := offset + modMarketGamePageSize
		if end > len(games) {
			end = len(games)
		}
		visible = games[offset:end]
	} else {
		visible = []*modMarketGame{}
	}

	data := map[string]any{
		"BaseURL":       s.ServerURL,
		"ServerName":    s.ServerName,
		"Title":         "Mod Market",
		"LoggedIn":      loggedIn,
		"Username":      username,
		"AvatarURL":     avatarURL,
		"IsAdmin":       s.IsAdmin(c),
		"Games":         visible,
		"GameCount":     len(games),
		"Query":         q,
		"Sort":          sort_by,
		"Page":          page,
		"TotalPages":    total_pages,
		"HasPrev":       page > 1,
		"HasNext":       page < total_pages,
		"PrevURL":       modPageURL("/mods", q, sort_by, page-1),
		"NextURL":       modPageURL("/mods", q, sort_by, page+1),
		"SortURLName":   modPageURL("/mods", q, "name", 1),
		"SortURLMods":   modPageURL("/mods", q, "mods", 1),
		"SortURLNewest": modPageURL("/mods", q, "newest", 1),
		"SortURLDownloads": modPageURL("/mods", q, "downloads", 1),
	}

	c.Context().SetContentType("text/html; charset=utf-8")
	return c.Render("views/mods", data, "views/layouts/default")
}

// ModMarketGame 渲染某个游戏的模组市场页面，并支持用户级启用/禁用。
func (s *Server) ModMarketGame(c *fiber.Ctx) error {
	id := c.Params("id")

	loggedIn := s.Authorization.ValidFromNormal(c)
	username := ""
	avatarURL := "/assets/static/img/ui/placeholder_user.png"
	user_id := ""
	if loggedIn {
		if claims := s.Authorization.GetNormalClaims(c); claims != nil {
			user_id = claims.ULID
			username = claims.Username
			if user, err := s.Accounts.DB.GetUser(claims.ULID); err == nil && user != nil && user.Avatar != nil {
				avatarURL = user.Avatar.Link
			}
		}
	}

	notFound := func() error {
		data := map[string]any{
			"BaseURL":    s.ServerURL,
			"LoggedIn":   loggedIn,
			"Username":   username,
			"AvatarURL":  avatarURL,
			"ServerName": s.ServerName,
			"Title":      "Whoops!",
			"IsAdmin":    s.IsAdmin(c),
		}
		c.Context().SetContentType("text/html; charset=utf-8")
		c.Status(fiber.StatusNotFound)
		return c.Render("views/play_not_found", data, "views/layouts/default")
	}

	if s.DB == nil || !cmlValidID(id) {
		return notFound()
	}

	game := s.DB.GetGame(id)
	if game == nil || !game.State.Read(constants.GAME_IS_ACTIVE) {
		return notFound()
	}

	settings := map[string]bool{}
	configs := map[string]string{}
	favorites := map[string]bool{}
	if user_id != "" {
		if values, err := s.DB.GetUserModSettings(user_id, game.ID); err == nil {
			settings = values
		}
		if values, err := s.DB.GetUserModConfigs(user_id, game.ID); err == nil {
			configs = values
		}
		if values, err := s.DB.GetUserModFavorites(user_id, game.ID); err == nil {
			favorites = values
		}
	}

	favorite_counts, fav_err := s.DB.GetModFavoriteCounts(game.ID)
	if fav_err != nil {
		log.Warnf("[CML] failed to load mod favorites for %s: %v", game.ID, fav_err)
		favorite_counts = map[string]int64{}
	}

	stats, err := s.DB.GetModStats(game.ID)
	if err != nil {
		log.Warnf("[CML] failed to load mod stats for %s: %v", game.ID, err)
		stats = map[string]*types.ModStat{}
	}
	review_summary, err := s.DB.GetModReviewSummary(game.ID)
	if err != nil {
		log.Warnf("[CML] failed to load mod reviews for %s: %v", game.ID, err)
		review_summary = map[string]*database.ModReviewSummary{}
	}

	entries := s.cmlCatalog(game.ID)
	mods := make([]*modMarketEntry, 0, len(entries))
	for _, entry := range entries {
		enabled := entry.DefaultEnabled
		if value, exists := settings[entry.ID]; exists {
			enabled = value
		}

		fields := cmlModSettingFields(entry.Manifest, cmlParseModConfig(configs[entry.ID]))

		entry_stats := stats[entry.ID]
		var downloads, enables int64
		if entry_stats != nil {
			downloads = entry_stats.Downloads
			enables = entry_stats.Enables
		}

		rating := ""
		var review_count int64
		if summary := review_summary[entry.ID]; summary != nil {
			review_count = summary.Count
			rating = modFormatRating(summary.Average)
		}

		// 历史版本可逐一下载，便于玩家回退。
		versions := make([]modVersionView, 0)
		for _, version := range cmlmods.ReadVersions(s.HostedPath, game.ID, entry.ID) {
			versions = append(versions, modVersionView{
				Version: version.Version,
				DownloadURL: "/api/v1/games/" + game.ID + "/mods/" + entry.ID +
					"/versions/" + url.PathEscape(version.Version) + "/download",
			})
		}

		mods = append(mods, &modMarketEntry{
			ID:             entry.ID,
			Name:           cmlManifestString(entry.Manifest, "name", entry.ID),
			Description:    cmlManifestString(entry.Manifest, "description", ""),
			Author:         cmlManifestString(entry.Manifest, "author", ""),
			Version:        cmlManifestString(entry.Manifest, "version", ""),
			Order:          cmlOrder(entry.Manifest),
			DefaultEnabled: entry.DefaultEnabled,
			Enabled:        enabled,
			HasSettings:    len(fields) > 0,
			Settings:       fields,
			Downloads:      downloads,
			Enables:        enables,
			Rating:         rating,
			ReviewCount:    review_count,
			Permissions:    entry.Permissions,
			Warnings:       entry.Warnings,
			HasWarnings:    len(entry.Warnings) > 0,
			Versions:       versions,
			Favorited:      favorites[entry.ID],
			FavoriteCount:  favorite_counts[entry.ID],
		})
	}

	q := modClampQuery(c.Query("q"))
	sort_by := c.Query("sort")
	switch sort_by {
	case "name", "downloads", "rating":
	default:
		sort_by = ""
	}

	// 「只看收藏」筛选，仅对已登录用户生效。
	fav_only := c.Query("fav") == "1" && user_id != ""
	if fav_only {
		filtered := make([]*modMarketEntry, 0, len(mods))
		for _, mod := range mods {
			if mod.Favorited {
				filtered = append(filtered, mod)
			}
		}
		mods = filtered
	}

	if q != "" {
		needle := strings.ToLower(q)
		filtered := make([]*modMarketEntry, 0, len(mods))
		for _, mod := range mods {
			if strings.Contains(strings.ToLower(mod.Name), needle) ||
				strings.Contains(strings.ToLower(mod.Description), needle) ||
				strings.Contains(strings.ToLower(mod.Author), needle) ||
				strings.Contains(strings.ToLower(mod.ID), needle) {
				filtered = append(filtered, mod)
			}
		}
		mods = filtered
	}

	switch sort_by {
	case "name":
		sort.SliceStable(mods, func(i, j int) bool {
			return strings.ToLower(mods[i].Name) < strings.ToLower(mods[j].Name)
		})
	case "downloads":
		sort.SliceStable(mods, func(i, j int) bool {
			if mods[i].Downloads == mods[j].Downloads {
				return strings.ToLower(mods[i].Name) < strings.ToLower(mods[j].Name)
			}
			return mods[i].Downloads > mods[j].Downloads
		})
	case "rating":
		sort.SliceStable(mods, func(i, j int) bool {
			left, _ := strconv.ParseFloat(mods[i].Rating, 64)
			right, _ := strconv.ParseFloat(mods[j].Rating, 64)
			if left == right {
				return mods[i].ReviewCount > mods[j].ReviewCount
			}
			return left > right
		})
	default:
		sort.SliceStable(mods, func(i, j int) bool {
			if mods[i].Order == mods[j].Order {
				return mods[i].Name < mods[j].Name
			}
			return mods[i].Order < mods[j].Order
		})
	}

	page, _ := strconv.Atoi(c.Query("page"))
	page, total_pages, offset := modPageWindow(len(mods), page, modMarketModPageSize)
	visible := mods
	if offset < len(mods) {
		end := offset + modMarketModPageSize
		if end > len(mods) {
			end = len(mods)
		}
		visible = mods[offset:end]
	} else {
		visible = []*modMarketEntry{}
	}

	var game_thumbnail string
	if game.Thumbnail != nil {
		game_thumbnail = game.Thumbnail.Link
	}

	base_path := "/mods/" + game.ID
	data := map[string]any{
		"BaseURL":         s.ServerURL,
		"ServerName":      s.ServerName,
		"Title":           game.Name + " - Mod Market",
		"LoggedIn":        loggedIn,
		"Username":        username,
		"AvatarURL":       avatarURL,
		"IsAdmin":         s.IsAdmin(c),
		"GameID":          game.ID,
		"GameName":        game.Name,
		"GameDeveloper":   game.Developer.Name,
		"GameThumbnail":   game_thumbnail,
		"GameDescription": game.Description,
		"Mods":            visible,
		"ModCount":        len(mods),
		"Query":           q,
		"Sort":            sort_by,
		"Page":            page,
		"TotalPages":      total_pages,
		"HasPrev":         page > 1,
		"HasNext":         page < total_pages,
		"FavOnly":         fav_only,
		"FavURL":          modPageURLFav(base_path, q, sort_by, 1, !fav_only),
		"PrevURL":         modPageURLFav(base_path, q, sort_by, page-1, fav_only),
		"NextURL":         modPageURLFav(base_path, q, sort_by, page+1, fav_only),
		"SortURLName":     modPageURLFav(base_path, q, "name", 1, fav_only),
		"SortURLDownloads": modPageURLFav(base_path, q, "downloads", 1, fav_only),
		"SortURLRating":   modPageURLFav(base_path, q, "rating", 1, fav_only),
		"SortURLDefault":  modPageURLFav(base_path, q, "", 1, fav_only),
	}

	c.Context().SetContentType("text/html; charset=utf-8")
	return c.Render("views/mods_game", data, "views/layouts/default")
}

// cmlModForAPI 校验并返回请求路径中的游戏与 mod。
// mod 必须存在于该游戏的模组目录中，否则直接写入响应。
func (s *Server) cmlModForAPI(c *fiber.Ctx) (*types.DeveloperGame, *cmlCatalogEntry, bool) {
	mod_id := c.Params("mod")
	if !cmlValidID(mod_id) {
		c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid mod id"})
		return nil, nil, false
	}

	game, ok := s.cmlGameForAPI(c)
	if !ok {
		return nil, nil, false
	}

	for _, entry := range s.cmlCatalog(game.ID) {
		if entry.ID == mod_id {
			return game, &entry, true
		}
	}

	c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "mod not found"})
	return nil, nil, false
}

// modReviewPayload 是评论接口的统一响应体。
func (s *Server) modReviewPayload(game_id string, mod_id string, viewer_id string) (fiber.Map, error) {
	summary, err := s.DB.GetModReviewSummary(game_id)
	if err != nil {
		return nil, err
	}

	reviews, err := s.DB.ListModReviews(game_id, mod_id, 100)
	if err != nil {
		return nil, err
	}

	items := make([]fiber.Map, 0, len(reviews))
	for _, row := range reviews {
		username := ""
		avatar := ""
		if row.User != nil {
			username = row.User.Username
			if row.User.Avatar != nil {
				avatar = row.User.Avatar.Link
			}
		}
		if username == "" {
			username = "User"
		}

		items = append(items, fiber.Map{
			"id":        row.ID,
			"username":  username,
			"avatar":    avatar,
			"rating":    row.Rating,
			"content":   row.Content,
			"createdAt": row.CreatedAt,
			"updatedAt": row.UpdatedAt,
			"mine":      viewer_id != "" && row.UserID == viewer_id,
		})
	}

	var count int64
	var average float64
	if item := summary[mod_id]; item != nil {
		count = item.Count
		average = item.Average
	}

	return fiber.Map{
		"gameId": game_id,
		"modId":  mod_id,
		"summary": fiber.Map{
			"count":   count,
			"average": average,
			"text":    modFormatRating(average),
		},
		"reviews": items,
	}, nil
}

// ModReviews 返回某个 mod 的评分汇总与评论列表。
// GET /api/v1/games/:id/mods/:mod/reviews
func (s *Server) ModReviews(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	payload, err := s.modReviewPayload(game.ID, entry.ID, s.cmlCurrentUserID(c))
	if err != nil {
		log.Errorf("[CML] failed to load reviews for %s/%s: %v", game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load reviews"})
	}

	return c.JSON(fiber.Map{"ok": true, "data": payload})
}

// ModReviewSubmit 创建或更新当前用户对某个 mod 的评分与评论。
// POST /api/v1/games/:id/mods/:mod/reviews
func (s *Server) ModReviewSubmit(c *fiber.Ctx) error {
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
		Rating  int    `json:"rating"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(c.Body(), &payload); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid json body"})
	}
	if payload.Rating < 1 || payload.Rating > 5 {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "rating must be between 1 and 5"})
	}

	content := strings.TrimSpace(payload.Content)
	if utf8.RuneCountInString(content) > 1000 {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "review is too long (max 1000 characters)"})
	}

	previous, err := s.DB.GetUserModReview(user_id, game.ID, entry.ID)
	if err != nil {
		log.Errorf("[CML] failed to read review %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to save review"})
	}

	if _, err := s.DB.UpsertModReview(user_id, game.ID, entry.ID, uint8(payload.Rating), content); err != nil {
		log.Errorf("[CML] failed to save review %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to save review"})
	}

	action := "Posted"
	if previous != nil {
		action = "Updated"
	}
	common.LogEvent(s.DB.DB, &types.UserEvent{
		UserID:     user_id,
		EventID:    "mod_review_posted",
		Details:    action + " a review for mod " + entry.ID + " in " + game.Name + " (" + game.ID + ")",
		Successful: true,
	})

	payload_out, err := s.modReviewPayload(game.ID, entry.ID, user_id)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load reviews"})
	}
	return c.JSON(fiber.Map{"ok": true, "data": payload_out})
}

// ModReviewDelete 删除当前用户对某个 mod 的评论。
// DELETE /api/v1/games/:id/mods/:mod/reviews
func (s *Server) ModReviewDelete(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")

	game, entry, ok := s.cmlModForAPI(c)
	if !ok {
		return nil
	}

	user_id := s.cmlCurrentUserID(c)
	if user_id == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "login required"})
	}

	deleted, err := s.DB.DeleteModReview(user_id, game.ID, entry.ID)
	if err != nil {
		log.Errorf("[CML] failed to delete review %s/%s/%s: %v", user_id, game.ID, entry.ID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to delete review"})
	}
	if !deleted {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "review not found"})
	}

	common.LogEvent(s.DB.DB, &types.UserEvent{
		UserID:     user_id,
		EventID:    "mod_review_deleted",
		Details:    "Deleted a review for mod " + entry.ID + " in " + game.Name + " (" + game.ID + ")",
		Successful: true,
	})

	payload_out, err := s.modReviewPayload(game.ID, entry.ID, user_id)
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to load reviews"})
	}
	return c.JSON(fiber.Map{"ok": true, "data": payload_out})
}
