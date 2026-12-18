package plugins

import (
	"context"
	"fmt"
	"strings"
)

// Cloud115CallbackTarget uses the plugin's default CID or its sole named
// folder. A list without a default needs an explicit choice in the web UI.
func (s *Service) Cloud115CallbackTarget(ctx context.Context, offline bool) (cid, name string, err error) {
	if offline && !s.configBool(ctx, "cloud115", "auto_offline", false) {
		return "", "", fmt.Errorf("%w: 115 自动离线下载未开启", ErrInvalidArgument)
	}
	return s.cloud115Target(ctx, offline)
}

func (s *Service) cloud115Target(ctx context.Context, offline bool) (cid, name string, err error) {
	def, err := s.GetPlugin(ctx, "cloud115")
	if err != nil {
		return "", "", err
	}
	if !def.Enabled {
		return "", "", ErrPluginDisabled
	}
	row, err := s.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		return "", "", err
	}
	get := func(key string) string {
		value, _ := row.Config[key].(string)
		return strings.TrimSpace(value)
	}
	folders := get("folders")
	cid = get("target_cid")
	if offline {
		if offlineFolders := get("offline_folders"); offlineFolders != "" {
			folders = offlineFolders
			cid = ""
		}
	}

	choices := make(map[string]string)
	for _, entry := range strings.Split(folders, ",") {
		folderName, folderCID, ok := strings.Cut(entry, ":")
		if ok && strings.TrimSpace(folderCID) != "" {
			choices[strings.TrimSpace(folderCID)] = strings.TrimSpace(folderName)
		}
	}
	if cid == "" || cid == "0" {
		switch len(choices) {
		case 0:
			if folders != "" {
				return "", "", fmt.Errorf("%w: 115 目标文件夹格式无效", ErrInvalidArgument)
			}
			cid = "0"
		case 1:
			for onlyCID := range choices {
				cid = onlyCID
			}
		default:
			return "", "", fmt.Errorf("%w: 请配置唯一的 115 目标文件夹或默认目录 CID", ErrInvalidArgument)
		}
	}
	name = choices[cid]
	if cid == "0" {
		name = "根目录"
	}
	return cid, name, nil
}
