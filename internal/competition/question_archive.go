package competition

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"path"
	"strings"

	"guanlan/internal/environment"
)

type questionArchive struct {
	manifest string
	files    map[string]*zip.File
}

// Inflate entries on the server and check their integrity without materializing
// untrusted filenames on the host.
func (s *Service) PreviewQuestionArchive(ctx context.Context, resourceID string, src io.ReaderAt, size int64) (QuestionManifestPreview, error) {
	archive, data, err := readQuestionArchive(ctx, src, size, false)
	if err != nil {
		return QuestionManifestPreview{}, err
	}
	return s.prepareQuestionResource(ctx, resourceID, data, archive, 0)
}

func readQuestionArchive(ctx context.Context, src io.ReaderAt, size int64, forInstance bool) (*questionArchive, []byte, error) {
	r, err := zip.NewReader(src, size)
	if err != nil {
		return nil, nil, invalid("无法读取 ZIP，请检查压缩包是否完整")
	}
	if len(r.File) > 4096 {
		return nil, nil, invalid("ZIP 最多允许 4096 个条目")
	}
	var manifest *zip.File
	var expanded uint64
	files := make(map[string]*zip.File, len(r.File))
	for _, entry := range r.File {
		name := strings.TrimSuffix(entry.Name, "/")
		mode := entry.Mode()
		if !environment.CleanFile(name) || name == "." || len(name) > 4096 {
			return nil, nil, invalid("ZIP 包含无效路径")
		}
		if _, found := files[name]; found {
			return nil, nil, invalid("ZIP 包含重复路径：" + name)
		}
		if !mode.IsRegular() && !mode.IsDir() || entry.Flags&1 != 0 {
			return nil, nil, invalid("ZIP 仅支持未加密的普通文件和目录")
		}
		if forInstance && entry.UncompressedSize64 > (16<<30)-expanded {
			return nil, nil, invalid("ZIP 解压后最多支持 16 GiB")
		}
		expanded += entry.UncompressedSize64
		files[name] = nil
		if mode.IsRegular() {
			files[name] = entry
		}
		if mode.IsRegular() && path.Base(name) == "info.yaml" && !strings.HasPrefix(name, "__MACOSX/") {
			if manifest != nil {
				return nil, nil, invalid("ZIP 中有多个 info.yaml，请每次上传一个赛题")
			}
			if forInstance && entry.UncompressedSize64 > 16<<20 {
				return nil, nil, invalid("info.yaml 最多支持 16 MiB")
			}
			manifest = entry
		}
	}
	if manifest == nil {
		return nil, nil, invalid("ZIP 中缺少 info.yaml")
	}
	var yamlData bytes.Buffer
	for _, entry := range r.File {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		for parent := path.Dir(strings.TrimSuffix(entry.Name, "/")); parent != "."; parent = path.Dir(parent) {
			if files[parent] != nil {
				return nil, nil, invalid("ZIP 中的文件与目录路径冲突")
			}
		}
		if entry.Mode().IsDir() {
			continue
		}
		var dst io.Writer = io.Discard
		if entry == manifest {
			dst = &yamlData
		}
		rc, err := entry.Open()
		if err != nil {
			return nil, nil, invalid("ZIP 条目无法解压：" + entry.Name)
		}
		n, err := io.Copy(dst, rc)
		rc.Close()
		if err != nil || uint64(n) != entry.UncompressedSize64 {
			return nil, nil, invalid("ZIP 文件校验失败：" + entry.Name)
		}
	}
	return &questionArchive{manifest.Name, files}, yamlData.Bytes(), nil
}
