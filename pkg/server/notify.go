package server

import (
	"github.com/cloudlink-omega/storage/pkg/types"
	"github.com/gofiber/fiber/v2/log"
	"github.com/oklog/ulid/v2"
)

// notifyUser 写入一条站内通知，失败只记录日志，不影响主流程。
func (s *Server) notifyUser(user_id string, notif_type string, message string) {
	if s.DB == nil || user_id == "" || message == "" {
		return
	}

	row := &types.Notification{
		ID:      ulid.Make().String(),
		UserID:  user_id,
		Type:    notif_type,
		Message: message,
		Read:    false,
	}
	if err := s.DB.DB.Create(row).Error; err != nil {
		log.Warnf("[notify] failed to create notification for %s: %v", user_id, err)
	}
}

// notifyGameDeveloper 向游戏所属开发者账户的所有成员发送通知。
// 模组的作者字段只是展示用的字符串，因此审核、评论等事件以开发者成员为目标。
func (s *Server) notifyGameDeveloper(game *types.DeveloperGame, notif_type string, message string) {
	if s.DB == nil || game == nil {
		return
	}

	var members []*types.DeveloperMember
	if err := s.DB.DB.Where("developer_id = ?", game.DeveloperID).Find(&members).Error; err != nil {
		log.Warnf("[notify] failed to load developer members for %s: %v", game.DeveloperID, err)
		return
	}

	seen := map[string]bool{}
	for _, member := range members {
		if member == nil || member.UserID == "" || seen[member.UserID] {
			continue
		}
		seen[member.UserID] = true
		s.notifyUser(member.UserID, notif_type, message)
	}
}
