package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"guanlan/internal/database"
)

type platformSettings struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
}

const defaultPlatformName = "观澜"
const defaultPlatformSlogan = "观水有术，必观其澜。"

type platformSettingsFile struct {
	platformSettings
	Version int `json:"version"`
}

func (s *Server) readPlatformSettings() (platformSettings, error) {
	settings := platformSettings{Name: defaultPlatformName, Description: defaultPlatformSlogan}
	path := filepath.Join(s.root.Path, "config", "platform.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if !info.Mode().IsRegular() || info.Size() > 400<<10 {
		return settings, fmt.Errorf("invalid platform settings file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return settings, err
	}
	file := platformSettingsFile{platformSettings: settings}
	if err := json.Unmarshal(data, &file); err != nil {
		return settings, err
	}
	// Earlier versions also saved the defaults when an administrator only changed the icon.
	if file.Version == 0 {
		if file.Name == "华山平台" {
			file.Name = defaultPlatformName
		}
		if file.Description == "竞赛与训练" {
			file.Description = defaultPlatformSlogan
		}
	}
	return file.platformSettings, nil
}
func (s *Server) publicPlatformSettings(c *gin.Context) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	settings, err := s.readPlatformSettings()
	if err != nil {
		handleError(c, err)
		return
	}
	ok(c, 200, settings)
}
func (s *Server) platformSettings(c *gin.Context) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	settings, err := s.readPlatformSettings()
	if err != nil {
		handleError(c, err)
		return
	}
	paths := map[string]string{}
	for key, dir := range map[string]string{"settings": "config", "database": "data/database/huashan.db", "packages": "uploads/packages", "attachments": "uploads/attachments", "images": "images/archives", "templates": "challenges/templates", "runtime": "instances/runtime", "logs": "logs", "temp": "temp", "backups": "backups"} {
		paths[key] = filepath.Join(s.root.Path, dir)
	}
	publicHost := ""
	if s.runtime != nil {
		publicHost = s.runtime.PublicHost
	}
	autoStart, err := database.DockerAutoStart(c.Request.Context(), s.auth.DB, s.config.DockerAutoStartDefault)
	if err != nil {
		handleError(c, err)
		return
	}
	ok(c, 200, gin.H{"branding": settings, "root": s.root.Path, "platform_id": s.root.PlatformID, "paths": paths, "config_file": s.config.ConfigFile, "listen": s.config.Listen, "allowed_origin": s.config.AllowedOrigin, "secure_cookie": s.config.SecureCookie, "docker_endpoint": s.config.DockerEndpoint, "docker_auto_start": autoStart, "runtime_public_host": publicHost, "min_free_bytes": s.config.MinFreeBytes})
}

func (s *Server) saveDockerAutoStart(c *gin.Context) {
	var input struct {
		Enabled *bool `json:"docker_auto_start"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Enabled == nil {
		fail(c, 400, "INVALID_INPUT", "请选择是否随后端自动启动 Docker")
		return
	}
	if err := database.SetDockerAutoStart(c.Request.Context(), s.auth.DB, *input.Enabled); err != nil {
		handleError(c, err)
		return
	}
	ok(c, 200, gin.H{"docker_auto_start": *input.Enabled})
}

func (s *Server) savePlatformSettings(c *gin.Context) {
	var input platformSettings
	if c.ShouldBindJSON(&input) != nil {
		fail(c, 400, "INVALID_INPUT", "无效的平台设置")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 64 || utf8.RuneCountInString(input.Description) > 200 {
		fail(c, 400, "INVALID_INPUT", "平台名称须为1–64个字符，平台标语不超过200个字符")
		return
	}
	if input.Icon != "" {
		prefix, encoded, found := strings.Cut(input.Icon, ",")
		data, err := base64.StdEncoding.DecodeString(encoded)
		if !found || (prefix != "data:image/png;base64" && prefix != "data:image/jpeg;base64") || err != nil || len(data) > 256<<10 {
			fail(c, 400, "INVALID_ICON", "请使用不超过256 KB的 PNG 或 JPEG 图标")
			return
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width > 2048 || cfg.Height > 2048 || cfg.Width < 1 || cfg.Height < 1 || (format == "png" && prefix != "data:image/png;base64") || (format == "jpeg" && prefix != "data:image/jpeg;base64") {
			fail(c, 400, "INVALID_ICON", "图标须为有效的 PNG 或 JPEG，尺寸不超过2048×2048")
			return
		}
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	data, err := json.MarshalIndent(platformSettingsFile{platformSettings: input, Version: 1}, "", "  ")
	if err != nil {
		handleError(c, err)
		return
	}
	file, err := os.CreateTemp(filepath.Join(s.root.Path, "config"), ".platform-*")
	if err != nil {
		handleError(c, err)
		return
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), filepath.Join(s.root.Path, "config", "platform.json"))
	}
	if err != nil {
		handleError(c, err)
		return
	}
	ok(c, 200, input)
}
