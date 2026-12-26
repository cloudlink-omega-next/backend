package database

import (
	"github.com/cloudlink-omega/storage/pkg/types"
)

// UpdateUserProfile updates the user's editable profile fields. Nil fields are
// left unchanged.
func (d *Database) UpdateUserProfile(userID string, name *string, bio *string, location *string, website *string) error {
	updates := map[string]any{}

	if name != nil {
		updates["name"] = *name
	}
	if bio != nil {
		updates["bio"] = *bio
	}
	if location != nil {
		updates["location"] = *location
	}
	if website != nil {
		updates["website"] = *website
	}

	if len(updates) == 0 {
		return nil
	}

	return d.DB.Model(&types.User{}).Where("id = ?", userID).Updates(updates).Error
}

// CreateImage stores a new image record.
func (d *Database) CreateImage(image *types.Image) error {
	return d.DB.Create(image).Error
}

// UpdateUserAvatar points a user's avatar at the given image (nil clears it).
func (d *Database) UpdateUserAvatar(userID string, avatarID *string) error {
	return d.DB.Model(&types.User{}).Where("id = ?", userID).Update("avatar_id", avatarID).Error
}

// GetUserPlayedGames returns the games a user has played, most recent first.
func (d *Database) GetUserPlayedGames(userID string) ([]*types.UserPlayedGame, error) {
	var games []*types.UserPlayedGame
	if err := d.DB.Preload("DeveloperGame").Order("updated_at DESC").Where("user_id = ?", userID).Find(&games).Error; err != nil {
		return nil, err
	}
	return games, nil
}

// GetUserFriends returns the friendship edges of a user with the friend user preloaded.
func (d *Database) GetUserFriends(userID string) ([]*types.Friend, error) {
	var friends []*types.Friend
	if err := d.DB.Preload("Friend.Avatar").Where("user_id = ?", userID).Find(&friends).Error; err != nil {
		return nil, err
	}
	return friends, nil
}

// GetFriendRequestsCount returns how many pending friend requests a user has received.
func (d *Database) GetFriendRequestsCount(userID string) (int64, error) {
	var count int64
	if err := d.DB.Model(&types.FriendRequest{}).Where("receiver_id = ? AND status = ?", userID, "pending").Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// GetUserAchievements returns the achievements a user has earned.
func (d *Database) GetUserAchievements(userID string) ([]*types.Achievement, error) {
	var achievements []*types.Achievement
	if err := d.DB.Preload("Icon").Order("created_at DESC").Where("user_id = ?", userID).Find(&achievements).Error; err != nil {
		return nil, err
	}
	return achievements, nil
}
