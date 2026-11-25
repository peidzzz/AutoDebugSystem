package main

import (
	"os"
	"path/filepath"
	"testing"
)

// configDir 必须优先用环境变量，并让四个 *Path() 跟着走。
func TestConfigDirEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", dir)
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	if got := configDir(); got != dir {
		t.Fatalf("configDir() = %q, want %q", got, dir)
	}
	got, err := PwrDevPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "pwr_dev.ini"); got != want {
		t.Fatalf("PwrDevPath() = %q, want %q", got, want)
	}
}

// 没有环境变量时，配置目录是 exe 同级的 config 子目录。
func TestConfigDirDefaultSitsUnderExe(t *testing.T) {
	t.Setenv("SERIALMATEX_CONFIG_DIR", "")
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	if got, want := configDir(), filepath.Join(exeDir(), "config"); got != want {
		t.Fatalf("configDir() = %q, want %q", got, want)
	}
}

// 配置目录建不出来时必须退回 exe 同级：装在只读目录里也要能跑。
func TestConfigDirFallsBackWhenMkdirFails(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 把配置目录指到一个「文件的子路径」，MkdirAll 必然失败。
	t.Setenv("SERIALMATEX_CONFIG_DIR", filepath.Join(blocker, "config"))
	if got, want := configDir(), exeDir(); got != want {
		t.Fatalf("configDir() = %q, want fallback %q", got, want)
	}
}

// 旧配置文件要搬到配置目录，且搬完不留两份。
func TestMigrateLegacyConfigsMovesFiles(t *testing.T) {
	legacyDir := t.TempDir()
	targetDir := t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", targetDir)
	for _, name := range legacyConfigNames() {
		t.Setenv(migrateEnvFor(name), "")
		if err := os.WriteFile(filepath.Join(legacyDir, name), []byte("body-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	moved := migrateLegacyConfigs(legacyDir)
	if len(moved) != len(legacyConfigNames()) {
		t.Fatalf("moved = %v, want all %d files", moved, len(legacyConfigNames()))
	}
	for _, name := range legacyConfigNames() {
		got, err := os.ReadFile(filepath.Join(targetDir, name))
		if err != nil || string(got) != "body-"+name {
			t.Fatalf("%s not moved correctly: %q err=%v", name, got, err)
		}
		if _, err := os.Stat(filepath.Join(legacyDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be gone from legacy dir", name)
		}
	}
}

// 配置目录里已经有同名文件时，不能覆盖它，旧文件也不删。
func TestMigrateKeepsExistingTarget(t *testing.T) {
	legacyDir, targetDir := t.TempDir(), t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", targetDir)
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	if err := os.WriteFile(filepath.Join(legacyDir, "pwr_dev.ini"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "pwr_dev.ini"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	migrateLegacyConfigs(legacyDir)

	got, err := os.ReadFile(filepath.Join(targetDir, "pwr_dev.ini"))
	if err != nil || string(got) != "new" {
		t.Fatalf("target overwritten: %q err=%v", got, err)
	}
	legacy, err := os.ReadFile(filepath.Join(legacyDir, "pwr_dev.ini"))
	if err != nil || string(legacy) != "old" {
		t.Fatalf("legacy file lost: %q err=%v", legacy, err)
	}
}

// 某个文件设了环境变量覆盖时，不往用户指定的目录里搬东西。
func TestMigrateSkipsFileWithEnvOverride(t *testing.T) {
	legacyDir, elsewhere := t.TempDir(), t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", t.TempDir())
	t.Setenv("SERIALMATEX_PWRDEV_DIR", elsewhere)
	if err := os.WriteFile(filepath.Join(legacyDir, "pwr_dev.ini"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if moved := migrateLegacyConfigs(legacyDir); len(moved) != 0 {
		t.Fatalf("moved = %v, want none", moved)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "pwr_dev.ini")); !os.IsNotExist(err) {
		t.Fatal("must not move into an env-overridden dir")
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "pwr_dev.ini")); err != nil {
		t.Fatal("legacy file must stay")
	}
}

// rename 不可用（跨卷 / 被占用）时走复制+删除，内容必须完整且旧文件被清掉。
func TestMigrateFallsBackWhenRenameFails(t *testing.T) {
	legacyDir, targetDir := t.TempDir(), t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", targetDir)
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	body := "; 用户自己写的配置\n[Board]\nName=Board\nPWR-ON=0x01\n"
	if err := os.WriteFile(filepath.Join(legacyDir, "pwr_dev.ini"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := migrateRenameHook
	migrateRenameHook = func(string, string) error { return os.ErrPermission }
	t.Cleanup(func() { migrateRenameHook = orig })

	moved := migrateLegacyConfigs(legacyDir)
	if len(moved) != 1 || moved[0] != "pwr_dev.ini" {
		t.Fatalf("moved = %v, want [pwr_dev.ini]", moved)
	}
	got, err := os.ReadFile(filepath.Join(targetDir, "pwr_dev.ini"))
	if err != nil || string(got) != body {
		t.Fatalf("fallback copy mismatch: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "pwr_dev.ini")); !os.IsNotExist(err) {
		t.Fatal("legacy file should be removed after successful copy")
	}
}