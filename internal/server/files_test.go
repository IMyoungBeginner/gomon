// 文件路径校验测试：验证相对路径解析结果正确，且软链指向根目录外时被拒绝。
package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveFilePath(t *testing.T) {
	root := t.TempDir()
	s := &Server{filesRoot: root}

	okCases := []string{"", ".", "a.txt", "sub/a.txt", "sub/../a.txt"}
	for _, in := range okCases {
		if _, err := s.resolveFilePath(in); err != nil {
			t.Errorf("%q 应允许，得到 %v", in, err)
		}
	}

	badCases := []string{"..", "../etc/passwd", "/etc/passwd", "a/../../b", "sub/../../../etc"}
	for _, in := range badCases {
		if _, err := s.resolveFilePath(in); err == nil {
			t.Errorf("%q 应拒绝", in)
		}
	}
}

func TestResolveFilePathRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("当前环境无法创建软链: %v", err)
	}

	s := &Server{filesRoot: root}
	if _, err := s.resolveFilePath("link/secret.txt"); err == nil {
		t.Fatal("指向根目录外的软链应被拒绝")
	}
}
