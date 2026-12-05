package main

import (
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/andybalholm/brotli"
)

var textExts = map[string]bool{
	".css":         true,
	".html":        true,
	".js":          true,
	".json":        true,
	".map":         true,
	".svg":         true,
	".txt":         true,
	".webmanifest": true,
	".xml":         true,
}

// main 为构建后的前端资源生成 Brotli 和 Gzip 预压缩副本。
func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: precompress <assets-dir>")
		os.Exit(2)
	}
	root, err := os.OpenRoot(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "precompress:", err)
		os.Exit(1)
	}
	defer root.Close()
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !textExts[ext] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() < 1024 {
			return err
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if err := writeBrotli(root, name+".br", data); err != nil {
			return err
		}
		if err := writeGzip(root, name+".gz", data); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "precompress:", err)
		os.Exit(1)
	}
	fmt.Printf("预压缩完成：%d 个前端资源（.br + .gz）\n", count)
}

// writeBrotli 在输出根目录内写入指定文件的 Brotli 压缩副本。
func writeBrotli(root *os.Root, name string, data []byte) error {
	f, err := root.Create(name)
	if err != nil {
		return err
	}
	w := brotli.NewWriterLevel(f, 5)
	if _, err = w.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = w.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeGzip 在输出根目录内写入指定文件的 Gzip 压缩副本。
func writeGzip(root *os.Root, name string, data []byte) error {
	f, err := root.Create(name)
	if err != nil {
		return err
	}
	w, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		_ = f.Close()
		return err
	}
	if _, err = w.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = w.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
