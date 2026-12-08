package environment

import (
	"encoding/hex"
	"fmt"
	"strings"
)

type descriptor struct {
	MediaType, Digest string
	Size              int64
	Annotations       map[string]string
	Platform          *struct{ OS, Architecture string }
}

func (a imageArchive) blob(d descriptor) (string, error) {
	hash, ok := strings.CutPrefix(d.Digest, "sha256:")
	_, err := hex.DecodeString(hash)
	name := "blobs/sha256/" + hash
	f, found := a.files[name]
	if !ok || len(hash) != 64 || err != nil || !found || f.size != d.Size {
		return "", fmt.Errorf("OCI 描述符摘要或大小无效 %s", d.Digest)
	}
	return name, nil
}
func (a imageArchive) ociEntries() ([]dockerEntry, error) {
	type index struct{ Manifests []descriptor }
	var root index
	if err := a.metadata("index.json", 1<<20, &root); err != nil {
		return nil, err
	}
	var entries []dockerEntry
	var ref string
	for _, d := range root.Manifests {
		tag := d.Annotations["io.containerd.image.name"]
		if tag == "" {
			tag = d.Annotations["org.opencontainers.image.ref.name"]
		}
		if tag != "" {
			if ref != "" && tag != ref {
				return nil, fmt.Errorf("OCI 包中包含多个镜像名称")
			}
			ref = tag
		}
	}
	visited := map[string]bool{}
	var walk func(descriptor, int) error
	walk = func(d descriptor, depth int) error {
		if depth > 4 || len(visited) > 256 || visited[d.Digest] {
			return fmt.Errorf("OCI 索引重复或过大")
		}
		if d.Annotations["vnd.docker.reference.type"] == "attestation-manifest" {
			return nil
		}
		visited[d.Digest] = true
		name, err := a.blob(d)
		if err != nil {
			return err
		}
		switch d.MediaType {
		case "application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json":
			var idx index
			if err = a.metadata(name, 1<<20, &idx); err != nil {
				return err
			}
			for _, child := range idx.Manifests {
				if err = walk(child, depth+1); err != nil {
					return err
				}
			}
		case "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json":
			var m struct {
				Config descriptor
				Layers []descriptor
			}
			if err = a.metadata(name, 1<<20, &m); err != nil {
				return err
			}
			cfg, err := a.blob(m.Config)
			if err != nil {
				return err
			}
			if d.Platform != nil {
				var c struct{ OS, Architecture string }
				if err = a.metadata(cfg, 1<<20, &c); err != nil {
					return err
				}
				if c.OS != d.Platform.OS || c.Architecture != d.Platform.Architecture {
					return fmt.Errorf("OCI 索引与配置架构不一致")
				}
			}
			e := dockerEntry{Config: cfg}
			for _, layer := range m.Layers {
				p, err := a.blob(layer)
				if err != nil {
					return err
				}
				e.Layers = append(e.Layers, p)
			}
			entries = append(entries, e)
			if len(entries) > 2 {
				return fmt.Errorf("只能导入同一镜像的 amd64 和 arm64 版本")
			}
		default:
			return fmt.Errorf("不支持的 OCI 描述符类型 %s", d.MediaType)
		}
		return nil
	}
	for _, d := range root.Manifests {
		if err := walk(d, 0); err != nil {
			return nil, err
		}
	}
	return entries, nil
}
