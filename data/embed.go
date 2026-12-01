package data

import (
	"embed"
	"os"
	"path/filepath"
)

//go:embed 官方IPv4.txt 官方IPv6.txt 自定义IP.txt locations.json
var FS embed.FS

// BuiltinFiles 列出随安装包内嵌并释放到磁盘的默认文件
var BuiltinFiles = []string{
	"官方IPv4.txt",
	"官方IPv6.txt",
	"自定义IP.txt",
	"locations.json",
}

// EnsureLocalFiles 确保默认资源文件在本地数据目录存在，不存在时从内嵌资源释放
func EnsureLocalFiles(dir string) error {
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	for _, name := range BuiltinFiles {
		dst := filepath.Join(dir, name)
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			content, err := FS.ReadFile(name)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dst, content, 0644); err != nil {
				return err
			}
		}
	}
	return nil
}
