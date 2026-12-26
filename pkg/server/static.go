package server

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/log"
)

func StaticHandler(s *Server, group fiber.Router, hosted_path string) {
	// CML：拦截游戏入口 HTML，在内存中注入 mod 加载器（不修改磁盘文件）
	group.Use("/projects_public", s.CMLInject)
	group.Use("/projects_private", s.CMLInject)
	group.Get("/extensions/cml-loader.js", s.CMLLoader)

	group.Static("/projects_public", hosted_path+"/projects_public", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/developer_art", hosted_path+"/developer_art", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/game_art", hosted_path+"/game_art", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/thumbnail", hosted_path+"/thumbnails", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/extensions", hosted_path+"/extensions", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/avatars", hosted_path+"/avatars", fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})

	// CML：mod 仓库，按游戏 ID 分目录存放
	group.Static("/mods", filepath.Join(hosted_path, "mods"), fiber.Static{Compress: true, CacheDuration: time.Minute, Browse: true})
	group.Static("/projects_private", hosted_path+"/projects_private", fiber.Static{
		Compress:      true,
		CacheDuration: time.Minute,
		Next: func(c *fiber.Ctx) bool {

			// TODO: Properly implement checks to make sure the requesting user has permissions to access a private project file
			path := c.Request().URI().Path()
			segments := strings.Split(string(path), "/")
			fileName := segments[len(segments)-1]
			log.Debug(fileName)
			return !s.Authorization.ValidFromNormal(c)
		},
	})
}
