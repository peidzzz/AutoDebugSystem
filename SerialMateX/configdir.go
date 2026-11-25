package main

import (
	"os"
	"path/filepath"
	"strings"
)

// configDirName 是 exe 同级存放配置文件的子目录名；日志仍然留在 exe 同级。
const configDirName = "config"

// migrateRenameHook 让测试能模拟「rename 失败」（跨卷、被占用），
// 以便覆盖复制+删除的回退路径；生产环境恒为 os.Rename。
var migrateRenameHook = os.Rename

// exeDir 返回可执行文件所在目录；拿不到时退回当前工作目录，
// 宁可读不到配置，也不要因为拿不到路径而 panic。
func exeDir() string {
	if exePath, err := os.Executable(); err == nil {
		return filepath.Dir(exePath)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// configDir 返回配置目录：SERIALMATEX_CONFIG_DIR 优先，否则 <exe>\config。
// 目录建不出来（装在只读目录里）就退回 exe 同级 —— 少归整一层，
// 但保证程序还能启动、配置还能保存。
func configDir() string {
	dir := strings.TrimSpace(os.Getenv("SERIALMATEX_CONFIG_DIR"))
	if dir == "" {
		dir = filepath.Join(exeDir(), configDirName)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return exeDir()
	}
	return dir
}

// legacyConfigNames 是历史上散落在 exe 同级的四个配置文件名。
func legacyConfigNames() []string {
	return []string{pwrDevFileName, autoCmdFileName, taskCfgFileName, uiCfgFileName}
}

// migrateEnvFor 返回某个配置文件的目录覆盖变量名。
// 设了覆盖变量的文件不参与迁移 —— 用户是特意把它指到别处的，
// 我们不能把旧文件塞进那个目录。
func migrateEnvFor(name string) string {
	switch name {
	case pwrDevFileName:
		return "SERIALMATEX_PWRDEV_DIR"
	case autoCmdFileName:
		return "SERIALMATEX_AUTOCMD_DIR"
	case taskCfgFileName:
		return "SERIALMATEX_TASKCFG_DIR"
	case uiCfgFileName:
		return "SERIALMATEX_UICFG_DIR"
	default:
		return ""
	}
}

// migrateLegacyConfigs 把 legacyDir 里的旧配置文件搬到配置目录，只搬一次：
// 目标已存在就不动（用户可能已经在 config 里改过），旧文件也保留，
// 避免两边都缺。返回真正搬过去的文件名。
func migrateLegacyConfigs(legacyDir string) []string {
	targetDir := configDir()
	if sameDir(legacyDir, targetDir) {
		return nil
	}
	var moved []string
	for _, name := range legacyConfigNames() {
		if env := migrateEnvFor(name); env != "" && strings.TrimSpace(os.Getenv(env)) != "" {
			continue
		}
		src := filepath.Join(legacyDir, name)
		dst := filepath.Join(targetDir, name)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := migrateRenameHook(src, dst); err != nil {
			// 跨卷或权限导致 rename 失败时退回复制+删除：先原子写目标，
			// 写成功才删旧文件，避免留下半截配置被“目标已存在”永久保留。
			data, readErr := os.ReadFile(src)
			if readErr != nil {
				continue
			}
			if writeErr := writeFileAtomic(dst, string(data)); writeErr != nil {
				_ = os.Remove(dst) // 万一写了一半，清掉，下次启动再试
				continue
			}
			_ = os.Remove(src)
		}
		moved = append(moved, name)
	}
	return moved
}

// sameDir 比较两个路径是否指向同一个目录（大小写不敏感，Windows 语义）。
func sameDir(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}