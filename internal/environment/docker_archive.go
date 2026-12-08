package environment

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type dockerEntry struct {
	Config   string
	Layers   []string
	RepoTags []string
}
type archiveMember struct{ offset, size int64 }
type imageArchive struct {
	src   io.ReadSeeker
	files map[string]archiveMember
}

func (a imageArchive) open(name string) (io.Reader, int64, error) {
	f, ok := a.files[name]
	if !ok {
		return nil, 0, fmt.Errorf("镜像缺少文件 %s", name)
	}
	_, err := a.src.Seek(f.offset, 0)
	return io.LimitReader(a.src, f.size), f.size, err
}
func (a imageArchive) metadata(name string, limit int64, dst any) error {
	r, size, err := a.open(name)
	if err != nil {
		return err
	}
	if size > limit {
		return fmt.Errorf("镜像元数据 %s 过大", name)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
func scanImageArchive(src io.ReadSeeker) (imageArchive, error) {
	a := imageArchive{src: src, files: map[string]archiveMember{}}
	if _, err := src.Seek(0, 0); err != nil {
		return a, err
	}
	seen := map[string]bool{}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return a, err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !CleanFile(name) || seen[name] || len(seen) >= 65536 {
			return a, fmt.Errorf("镜像归档路径无效、重复或数量过多")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			return a, fmt.Errorf("镜像归档禁止链接和特殊文件")
		}
		if name == "manifest.yaml" {
			return a, fmt.Errorf("平台环境包格式无效，请检查 manifest.yaml 和镜像摘要")
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return a, fmt.Errorf("镜像归档不支持稀疏文件")
			}
		}
		offset, err := src.Seek(0, io.SeekCurrent)
		if err != nil {
			return a, err
		}
		a.files[name] = archiveMember{offset, h.Size}
		// OCI descriptors address blobs by the hash of their bytes.
		if digest, ok := strings.CutPrefix(name, "blobs/sha256/"); ok && len(digest) == 64 {
			sum := sha256.New()
			if _, err = io.Copy(sum, tr); err != nil {
				return a, err
			}
			if fmt.Sprintf("%x", sum.Sum(nil)) != digest {
				return a, fmt.Errorf("镜像文件摘要不匹配 %s", name)
			}
		}
	}
	buf := make([]byte, 32768)
	for {
		n, err := src.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return a, fmt.Errorf("TAR 结束标记后包含额外内容")
			}
		}
		if err == io.EOF {
			return a, nil
		}
		if err != nil {
			return a, err
		}
	}
}
func (a imageArchive) variants() (map[string]dockerEntry, []Port, bool, error) {
	var entries []dockerEntry
	_, docker := a.files["manifest.json"]
	if docker {
		if err := a.metadata("manifest.json", 64<<10, &entries); err != nil {
			return nil, nil, false, err
		}
	}
	original := docker && len(entries) == 1
	// Docker can emit only the native variant in manifest.json while the OCI index contains both.
	if _, ok := a.files["index.json"]; ok {
		indexed, err := a.ociEntries()
		if err != nil {
			return nil, nil, false, err
		}
		original = original && len(indexed) == 1 && indexed[0].Config == entries[0].Config && slices.Equal(indexed[0].Layers, entries[0].Layers)
		entries = indexed
	} else if len(entries) == 2 {
		if len(entries[0].RepoTags) == 0 || !slices.ContainsFunc(entries[0].RepoTags, func(tag string) bool { return tag != "" && slices.Contains(entries[1].RepoTags, tag) }) {
			return nil, nil, false, fmt.Errorf("多架构镜像须共享标签或属于同一 OCI 镜像索引")
		}
	}
	if len(entries) < 1 || len(entries) > 2 {
		return nil, nil, false, fmt.Errorf("需要一个 Linux 镜像的 amd64 或 arm64 版本")
	}
	variants := map[string]dockerEntry{}
	var exposed map[string]struct{}
	for i, e := range entries {
		var cfg struct {
			Architecture, OS string
			Config           struct{ ExposedPorts map[string]struct{} }
		}
		if err := a.metadata(e.Config, 1<<20, &cfg); err != nil {
			return nil, nil, false, err
		}
		if cfg.OS != "linux" || (cfg.Architecture != "amd64" && cfg.Architecture != "arm64") || variants[cfg.Architecture].Config != "" {
			return nil, nil, false, fmt.Errorf("镜像平台须为唯一的 linux/amd64 或 linux/arm64")
		}
		if len(e.Layers) == 0 {
			return nil, nil, false, fmt.Errorf("镜像缺少层")
		}
		for _, l := range e.Layers {
			if _, ok := a.files[l]; !ok {
				return nil, nil, false, fmt.Errorf("镜像缺少层 %s", l)
			}
		}
		variants[cfg.Architecture] = e
		if i > 0 && !maps.Equal(exposed, cfg.Config.ExposedPorts) {
			return nil, nil, false, fmt.Errorf("两个架构声明的服务端口不一致")
		}
		exposed = cfg.Config.ExposedPorts
	}
	keys := make([]string, 0, len(exposed))
	for k := range exposed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ports := []Port{}
	for _, k := range keys {
		p, proto, ok := strings.Cut(k, "/")
		if !ok {
			return nil, nil, false, fmt.Errorf("镜像端口无效")
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, nil, false, err
		}
		ports = append(ports, Port{Port: n, Protocol: proto, Public: true})
	}
	return variants, ports, original, nil
}

// writeVariant emits only the selected config and its ordered layers, without repository tags.
func (a imageArchive) writeVariant(dst io.Writer, e dockerEntry) error {
	tw := tar.NewWriter(dst)
	e.RepoTags = nil
	b, err := json.Marshal([]dockerEntry{e})
	if err != nil {
		return err
	}
	if err = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(b))}); err != nil {
		return err
	}
	if _, err = tw.Write(b); err != nil {
		return err
	}
	seen := map[string]bool{"manifest.json": true}
	for _, name := range append([]string{e.Config}, e.Layers...) {
		if seen[name] {
			continue
		}
		seen[name] = true
		r, n, err := a.open(name)
		if err != nil {
			return err
		}
		if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: n}); err != nil {
			return err
		}
		if _, err = io.CopyN(tw, r, n); err != nil {
			return err
		}
	}
	return tw.Close()
}

// WrapDockerArchive normalizes a Docker save or OCI archive without extracting layers to disk.
func WrapDockerArchive(src io.ReadSeeker, dst io.Writer) error {
	a, err := scanImageArchive(src)
	if err != nil {
		return err
	}
	vs, ports, original, err := a.variants()
	if err != nil {
		return err
	}
	m := Manifest{FormatVersion: 1, Version: "1.0", Services: []Service{{Key: "container", Image: "image", Ports: ports}}}
	im := Image{Key: "image"}
	tw := tar.NewWriter(dst)
	for _, arch := range []string{"amd64", "arm64"} {
		e, ok := vs[arch]
		if !ok {
			continue
		}
		emit := func(w io.Writer) error {
			if !original {
				return a.writeVariant(w, e)
			}
			if _, err := src.Seek(0, 0); err != nil {
				return err
			}
			_, err := io.Copy(w, src)
			return err
		}
		sum := sha256.New()
		var count countWriter
		if err = emit(io.MultiWriter(sum, &count)); err != nil {
			return err
		}
		v := ImageVariant{File: "images/" + arch + ".tar", SHA256: fmt.Sprintf("%x", sum.Sum(nil))}
		if len(vs) == 1 {
			v.File = "images/image.tar"
		}
		if im.File == "" {
			m.Architecture = arch
			im.File, im.SHA256 = v.File, v.SHA256
		} else {
			m.FormatVersion = 2
			m.Architecture = DualArchitecture
			im.ARM64 = &v
		}
		if err = tw.WriteHeader(&tar.Header{Name: v.File, Mode: 0600, Size: int64(count)}); err != nil {
			return err
		}
		if err = emit(tw); err != nil {
			return err
		}
	}
	m.Images = []Image{im}
	if err = m.Validate(); err != nil {
		return err
	}
	b, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	if err = tw.WriteHeader(&tar.Header{Name: "manifest.yaml", Mode: 0600, Size: int64(len(b))}); err != nil {
		return err
	}
	if _, err = tw.Write(b); err != nil {
		return err
	}
	return tw.Close()
}

type countWriter int64

func (c *countWriter) Write(b []byte) (int, error) { *c += countWriter(len(b)); return len(b), nil }
