package database

import (
	"errors"
	"time"

	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/oklog/ulid/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetUserModSettings returns a user's explicit mod enablement overrides for a game.
// Mods without an entry fall back to the game's default mod set.
func (d *Database) GetUserModSettings(user_id string, game_id string) (map[string]bool, error) {
	var rows []*types.UserModSetting
	if err := d.DB.Where("user_id = ? AND game_id = ?", user_id, game_id).Find(&rows).Error; err != nil {
		return nil, err
	}

	settings := make(map[string]bool, len(rows))
	for _, row := range rows {
		settings[row.ModID] = row.Enabled
	}
	return settings, nil
}

// SetUserModSetting creates or updates a user's enablement override for one mod.
// 使用 map 作为 Assign 参数，确保 enabled=false 这类零值也能写入数据库。
func (d *Database) SetUserModSetting(user_id string, game_id string, mod_id string, enabled bool) error {
	row := &types.UserModSetting{
		UserID:  user_id,
		GameID:  game_id,
		ModID:   mod_id,
		Enabled: enabled,
	}

	return d.DB.
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		Assign(map[string]any{"enabled": enabled}).
		FirstOrCreate(row).Error
}

// GetUserModConfigs returns each mod's saved settings JSON for a user and game.
func (d *Database) GetUserModConfigs(user_id string, game_id string) (map[string]string, error) {
	var rows []*types.UserModSetting
	if err := d.DB.Where("user_id = ? AND game_id = ?", user_id, game_id).Find(&rows).Error; err != nil {
		return nil, err
	}

	configs := make(map[string]string, len(rows))
	for _, row := range rows {
		if row.Settings != "" {
			configs[row.ModID] = row.Settings
		}
	}
	return configs, nil
}

// SetUserModConfig saves a mod's settings JSON without changing its enabled state.
// When no row exists yet, default_enabled is used so the mod keeps its default state.
func (d *Database) SetUserModConfig(user_id string, game_id string, mod_id string, settings string, default_enabled bool) error {
	var row types.UserModSetting
	err := d.DB.
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		First(&row).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		row = types.UserModSetting{
			UserID:   user_id,
			GameID:   game_id,
			ModID:    mod_id,
			Enabled:  default_enabled,
			Settings: settings,
		}
		return d.DB.Create(&row).Error
	}
	if err != nil {
		return err
	}

	return d.DB.
		Model(&types.UserModSetting{}).
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		Update("settings", settings).Error
}

// IncrementModDownload adds one to a mod's download counter.
func (d *Database) IncrementModDownload(game_id string, mod_id string) error {
	if err := d.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "game_id"}, {Name: "mod_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"downloads":  gorm.Expr("downloads + 1"),
			"updated_at": time.Now(),
		}),
	}).Create(&types.ModStat{GameID: game_id, ModID: mod_id, Downloads: 1}).Error; err != nil {
		return err
	}
	return d.bumpModDaily(game_id, mod_id, 1, 0)
}

// IncrementModEnable adds one to a mod's enable counter.
func (d *Database) IncrementModEnable(game_id string, mod_id string) error {
	if err := d.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "game_id"}, {Name: "mod_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"enables":    gorm.Expr("enables + 1"),
			"updated_at": time.Now(),
		}),
	}).Create(&types.ModStat{GameID: game_id, ModID: mod_id, Enables: 1}).Error; err != nil {
		return err
	}
	return d.bumpModDaily(game_id, mod_id, 0, 1)
}

// bumpModDaily 累加当天的下载 / 启用计数，用于开发者趋势图。
func (d *Database) bumpModDaily(game_id string, mod_id string, downloads int64, enables int64) error {
	day := time.Now().Format("2006-01-02")
	return d.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "game_id"}, {Name: "mod_id"}, {Name: "day"}},
		DoUpdates: clause.Assignments(map[string]any{
			"downloads":  gorm.Expr("downloads + ?", downloads),
			"enables":    gorm.Expr("enables + ?", enables),
			"updated_at": time.Now(),
		}),
	}).Create(&types.ModStatDaily{
		GameID:    game_id,
		ModID:     mod_id,
		Day:       day,
		Downloads: downloads,
		Enables:   enables,
	}).Error
}

// GetModStats returns all counters for a game, keyed by mod ID.
func (d *Database) GetModStats(game_id string) (map[string]*types.ModStat, error) {
	var rows []*types.ModStat
	if err := d.DB.Where("game_id = ?", game_id).Find(&rows).Error; err != nil {
		return nil, err
	}

	stats := make(map[string]*types.ModStat, len(rows))
	for _, row := range rows {
		stats[row.ModID] = row
	}
	return stats, nil
}

// ModReviewSummary 是某个 mod 的评分汇总。
type ModReviewSummary struct {
	Count   int64
	Average float64
}

// GetModReviewSummary 返回某游戏下每个 mod 的评论数量与平均分。
func (d *Database) GetModReviewSummary(game_id string) (map[string]*ModReviewSummary, error) {
	var rows []struct {
		ModID   string
		Total   int64
		Average float64
	}
	if err := d.DB.
		Model(&types.ModReview{}).
		Select("mod_id, COUNT(*) as total, AVG(rating) as average").
		Where("game_id = ?", game_id).
		Group("mod_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}

	summary := make(map[string]*ModReviewSummary, len(rows))
	for _, row := range rows {
		summary[row.ModID] = &ModReviewSummary{Count: row.Total, Average: row.Average}
	}
	return summary, nil
}

// GetUserModReview 返回某用户对某个 mod 的评论，不存在时返回 nil。
func (d *Database) GetUserModReview(user_id string, game_id string, mod_id string) (*types.ModReview, error) {
	var row types.ModReview
	err := d.DB.
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// UpsertModReview 创建或更新某用户对某个 mod 的评分与评论。
func (d *Database) UpsertModReview(user_id string, game_id string, mod_id string, rating uint8, content string) (*types.ModReview, error) {
	row, err := d.GetUserModReview(user_id, game_id, mod_id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		row = &types.ModReview{
			ID:      ulid.Make().String(),
			UserID:  user_id,
			GameID:  game_id,
			ModID:   mod_id,
			Rating:  rating,
			Content: content,
		}
		if err := d.DB.Create(row).Error; err != nil {
			return nil, err
		}
		return row, nil
	}

	if err := d.DB.Model(&types.ModReview{}).
		Where("id = ?", row.ID).
		Updates(map[string]any{"rating": rating, "content": content}).Error; err != nil {
		return nil, err
	}
	row.Rating = rating
	row.Content = content
	return row, nil
}

// ListModReviews 返回某个 mod 的评论列表（最新的在前），并预加载评论者信息。
func (d *Database) ListModReviews(game_id string, mod_id string, limit int) ([]*types.ModReview, error) {
	var rows []*types.ModReview
	query := d.DB.
		Where("game_id = ? AND mod_id = ?", game_id, mod_id).
		Order("updated_at DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Preload("User").Preload("User.Avatar").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// DeleteModReview 删除某用户对某个 mod 的评论，返回是否确实删除了记录。
func (d *Database) DeleteModReview(user_id string, game_id string, mod_id string) (bool, error) {
	result := d.DB.
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		Delete(&types.ModReview{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// IsModFavorited 判断某用户是否收藏了指定 mod。
func (d *Database) IsModFavorited(user_id string, game_id string, mod_id string) (bool, error) {
	var count int64
	err := d.DB.Model(&types.ModFavorite{}).
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		Count(&count).Error
	return count > 0, err
}

// AddModFavorite 幂等地写入一条收藏记录。
func (d *Database) AddModFavorite(user_id string, game_id string, mod_id string) error {
	row := &types.ModFavorite{UserID: user_id, GameID: game_id, ModID: mod_id}
	return d.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
}

// RemoveModFavorite 取消收藏。
func (d *Database) RemoveModFavorite(user_id string, game_id string, mod_id string) error {
	return d.DB.
		Where("user_id = ? AND game_id = ? AND mod_id = ?", user_id, game_id, mod_id).
		Delete(&types.ModFavorite{}).Error
}

// ListModFavorites 返回某用户的全部收藏。
func (d *Database) ListModFavorites(user_id string) ([]*types.ModFavorite, error) {
	var rows []*types.ModFavorite
	if err := d.DB.Where("user_id = ?", user_id).Order("created_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListModFavoriteUserIDs 返回收藏了指定 mod 的用户 ID 列表，用于发布更新通知。
func (d *Database) ListModFavoriteUserIDs(game_id string, mod_id string) ([]string, error) {
	var ids []string
	if err := d.DB.Model(&types.ModFavorite{}).
		Where("game_id = ? AND mod_id = ?", game_id, mod_id).
		Pluck("user_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// CountModFavorites 统计某个 mod 的收藏数。
func (d *Database) CountModFavorites(game_id string, mod_id string) (int64, error) {
	var count int64
	err := d.DB.Model(&types.ModFavorite{}).
		Where("game_id = ? AND mod_id = ?", game_id, mod_id).
		Count(&count).Error
	return count, err
}

// GetUserModFavorites 返回某用户在某游戏下收藏的 mod ID 集合。
func (d *Database) GetUserModFavorites(user_id string, game_id string) (map[string]bool, error) {
	var rows []*types.ModFavorite
	if err := d.DB.Where("user_id = ? AND game_id = ?", user_id, game_id).Find(&rows).Error; err != nil {
		return nil, err
	}
	favorites := make(map[string]bool, len(rows))
	for _, row := range rows {
		favorites[row.ModID] = true
	}
	return favorites, nil
}

// GetModFavoriteCounts 返回某游戏下每个 mod 的收藏数。
func (d *Database) GetModFavoriteCounts(game_id string) (map[string]int64, error) {
	var rows []struct {
		ModID string
		Total int64
	}
	if err := d.DB.Model(&types.ModFavorite{}).
		Select("mod_id, COUNT(*) as total").
		Where("game_id = ?", game_id).
		Group("mod_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(rows))
	for _, row := range rows {
		counts[row.ModID] = row.Total
	}
	return counts, nil
}

// CreateModReport 写入一条模组举报记录。
func (d *Database) CreateModReport(report *types.ModReport) error {
	return d.DB.Create(report).Error
}

// ListModReports 返回举报列表，status 为空时返回全部。
func (d *Database) ListModReports(status string, limit int) ([]*types.ModReport, error) {
	var rows []*types.ModReport
	query := d.DB.Preload("Reporter").Preload("Game").Order("created_at DESC")
	if status != "" {
		query = query.Where("status = ?", status)
	}
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// GetModReport 读取单条举报。
func (d *Database) GetModReport(id string) (*types.ModReport, error) {
	var row types.ModReport
	err := d.DB.Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// UpdateModReport 更新举报状态与处理结果。
func (d *Database) UpdateModReport(id string, status string, resolution string) error {
	return d.DB.Model(&types.ModReport{}).
		Where("id = ?", id).
		Updates(map[string]any{"status": status, "resolution": resolution}).Error
}

// CountPendingModReports 统计待处理举报数量，用于管理员面板角标。
func (d *Database) CountPendingModReports() (int64, error) {
	var count int64
	err := d.DB.Model(&types.ModReport{}).Where("status = ?", "pending").Count(&count).Error
	return count, err
}

// GetModStates 返回某游戏下所有已下架 mod 的状态，key 为 mod ID。
// 没有记录的 mod 视为 active，不在此表中。
func (d *Database) GetModStates(game_id string) (map[string]*types.ModState, error) {
	var rows []*types.ModState
	if err := d.DB.Where("game_id = ? AND status <> ?", game_id, "active").Find(&rows).Error; err != nil {
		return nil, err
	}
	states := make(map[string]*types.ModState, len(rows))
	for _, row := range rows {
		states[row.ModID] = row
	}
	return states, nil
}

// ListRemovedMods 返回全部已下架的 mod，供管理员恢复。
func (d *Database) ListRemovedMods() ([]*types.ModState, error) {
	var rows []*types.ModState
	if err := d.DB.Where("status = ?", "removed").Order("updated_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// SetModState 写入或更新某个 mod 的治理状态。
func (d *Database) SetModState(game_id string, mod_id string, status string, reason string) error {
	row := &types.ModState{GameID: game_id, ModID: mod_id, Status: status, Reason: reason}
	return d.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "game_id"}, {Name: "mod_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"status":     status,
			"reason":     reason,
			"updated_at": time.Now(),
		}),
	}).Create(row).Error
}

// GetModDailyStats 返回某个 mod 最近 days 天的每日统计（按日期升序）。
func (d *Database) GetModDailyStats(game_id string, mod_id string, days int) ([]*types.ModStatDaily, error) {
	if days < 1 {
		days = 14
	}
	since := time.Now().AddDate(0, 0, -days+1).Format("2006-01-02")
	var rows []*types.ModStatDaily
	if err := d.DB.
		Where("game_id = ? AND mod_id = ? AND day >= ?", game_id, mod_id, since).
		Order("day ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// GetModRatingDistribution 返回某个 mod 的 1-5 星评分分布。
func (d *Database) GetModRatingDistribution(game_id string, mod_id string) (map[int]int64, error) {
	var rows []struct {
		Rating int
		Total  int64
	}
	if err := d.DB.Model(&types.ModReview{}).
		Select("rating, COUNT(*) as total").
		Where("game_id = ? AND mod_id = ?", game_id, mod_id).
		Group("rating").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	dist := map[int]int64{1: 0, 2: 0, 3: 0, 4: 0, 5: 0}
	for _, row := range rows {
		if row.Rating >= 1 && row.Rating <= 5 {
			dist[row.Rating] = row.Total
		}
	}
	return dist, nil
}
