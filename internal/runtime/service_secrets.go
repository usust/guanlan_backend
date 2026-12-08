package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxServiceSecrets = 16
	maxSecretBytes    = 64 << 10
)

var packageDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The directory belongs to the administrator. The uploaded package supplies
// neither host paths nor secret values. All engine nodes use the manager's root.
func (m *Manager) installServiceSecrets(ctx context.Context, container, sha, service string) error {
	if sha == "" {
		return nil
	}
	if !packageDigest.MatchString(sha) || !validSecretComponent(service) {
		return errors.New("环境包摘要或服务标识无效")
	}
	dir, err := openServiceSecretDir(m.Root, sha, service)
	if err != nil || dir == nil {
		return err
	}
	defer dir.Close()
	archive, err := serviceSecretArchive(dir)
	if err != nil || archive == nil {
		return err
	}
	endpoint := "/containers/" + url.PathEscape(container) + "/archive?path=/&noOverwriteDirNonDir=1"
	err = m.Engine.send(ctx, http.MethodPut, endpoint, archive, "application/x-tar", nil)
	if err != nil {
		// Engine error bodies can contain untrusted data from the request.
		var apiErr *dockerAPIError
		if errors.As(err, &apiErr) {
			return fmt.Errorf("Docker 写入 /run/secrets 失败（HTTP %d）", apiErr.Status)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Docker 写入 /run/secrets 失败，请检查节点连接")
	}
	return nil
}

func validSecretComponent(name string) bool {
	return name != "." && fs.ValidPath(name) && filepath.IsLocal(name) && !strings.ContainsAny(name, `/\:`)
}

// Pin each directory before descending, including while an operator rotates
// credentials. A symlink to another package or service must never be followed.
func openServiceSecretDir(root, sha, service string) (*os.Root, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"config", "runtime-secrets", sha, service} {
		info, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			dir.Close()
			return nil, nil
		}
		if err != nil || !info.IsDir() {
			dir.Close()
			return nil, errors.New("凭据目录必须为实际目录")
		}
		next, err := dir.OpenRoot(name)
		dir.Close()
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, errors.New("凭据目录在读取期间发生变化，请重试")
		}
		dir = next
	}
	return dir, nil
}

func serviceSecretArchive(dir *os.Root) (*bytes.Buffer, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	names, err := d.Readdirnames(maxServiceSecrets + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	if len(names) > maxServiceSecrets {
		return nil, fmt.Errorf("每个服务最多支持 %d 个凭据文件", maxServiceSecrets)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "run/secrets/", Typeflag: tar.TypeDir, Mode: 0700}); err != nil {
		return nil, err
	}
	for _, name := range names {
		if !validSecretComponent(name) {
			return nil, errors.New("凭据文件名无效")
		}
		data, err := readServiceSecret(dir, name)
		if err != nil {
			return nil, err
		}
		if err := tw.WriteHeader(&tar.Header{Name: "run/secrets/" + name, Typeflag: tar.TypeReg, Mode: 0400, Size: int64(len(data))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}

func readServiceSecret(dir *os.Root, name string) ([]byte, error) {
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("凭据文件必须为普通文件")
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|secretReadFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("凭据文件在读取期间发生变化，请重试")
	}
	if !singleSecretLink(f, opened) {
		return nil, errors.New("凭据文件不能为硬链接")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSecretBytes {
		return nil, fmt.Errorf("单个凭据文件最多支持 %d 字节", maxSecretBytes)
	}
	return data, nil
}
