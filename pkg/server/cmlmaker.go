package server

import (
	"github.com/gofiber/fiber/v2"
)

// CMLMaker 渲染 CMLMaker 低代码模组编辑页面。
func (s *Server) CMLMaker(c *fiber.Ctx) error {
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

	data := map[string]any{
		"BaseURL":    s.ServerURL,
		"ServerName": s.ServerName,
		"Title":      "CMLMaker",
		"LoggedIn":   loggedIn,
		"Username":   username,
		"AvatarURL":  avatarURL,
		"IsAdmin":    s.IsAdmin(c),
	}

	c.Context().SetContentType("text/html; charset=utf-8")
	return c.Render("views/cmlmaker", data, "views/layouts/default")
}
