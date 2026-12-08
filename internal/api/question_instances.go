package api

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"guanlan/internal/auth"
	"guanlan/internal/competition"
	"guanlan/internal/environment"
	"guanlan/internal/storage"
)

// Each import owns unique paths until the database commits their references.
type instanceImport struct {
	server *Server
	files  []competition.Attachment
	paths  []string
}

func (i *instanceImport) cleanup() {
	for _, p := range i.paths {
		_ = os.Remove(p)
	}
}

func (s *Server) instantiateQuestion(c *gin.Context) {
	version, err := strconv.Atoi(c.Query("version"))
	key := c.GetHeader("Idempotency-Key")
	if _, e := hex.DecodeString(key); err != nil || version < 1 || e != nil || len(key) != 32 || c.ContentType() != "application/zip" {
		fail(c, 400, "INVALID_INPUT", "请选择赛题资源版本并上传 ZIP")
		return
	}
	select {
	case s.packageSlots <- struct{}{}:
		defer func() { <-s.packageSlots }()
	default:
		fail(c, 429, "PACKAGE_UPLOAD_BUSY", "已有资源包正在处理，请稍后重试")
		return
	}
	ctx := c.Request.Context()
	imp := instanceImport{server: s}
	defer imp.cleanup()
	archiveID := auth.RandomToken()
	archivePath := filepath.Join(s.root.Path, "uploads/attachments", archiveID)
	f, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		handleError(c, err)
		return
	}
	imp.paths = append(imp.paths, archivePath)
	defer f.Close()
	hash := sha256.New()
	size, err := s.copyInstanceUpload(ctx, io.MultiWriter(f, hash), c.Request.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			fail(c, 413, "ZIP_TOO_LARGE", "ZIP 最大为 16 GiB")
		} else {
			catalogError(c, err)
		}
		return
	}
	service := s.competitions()
	resource := c.Param("id")
	bundle, err := service.ReadInstanceBundle(ctx, resource, version, f, size)
	if err != nil {
		catalogError(c, err)
		return
	}
	imp.files = append(imp.files, competition.Attachment{FileID: archiveID, Name: "赛题资源包.zip", Size: size})
	if err = imp.attachFiles(bundle); err != nil {
		catalogError(c, err)
		return
	}
	pkg, sha, err := imp.attachPackages(ctx, bundle)
	if err != nil {
		catalogError(c, err)
		return
	}
	origin := competition.InstanceOrigin{ResourceID: resource, Version: version, ArchiveFile: archiveID}
	requestKey := fmt.Sprintf("%s/%s/%d/%s/%x", actor(c), resource, version, key, hash.Sum(nil))
	id, created, err := service.SaveQuestionInstance(ctx, actor(c), requestKey, origin, bundle, imp.files, pkg, sha)
	if err != nil {
		catalogError(c, err)
		return
	}
	status := 200
	if created {
		imp.paths = nil
		status = 201
	}
	ok(c, status, gin.H{"id": id, "warnings": bundle.Warnings})
}

func (s *Server) copyInstanceUpload(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	var total int64
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := src.Read(buf)
		if n > 0 {
			if e := storage.CheckDiskBudget(s.root.Path, uint64(n), s.config.MinFreeBytes); e != nil {
				return total, &competition.ValidationError{Message: "磁盘剩余空间不足"}
			}
			if _, e := dst.Write(buf[:n]); e != nil {
				return total, e
			}
			total += int64(n)
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

func (i *instanceImport) writeEntry(entry *zip.File, dst string) error {
	if err := storage.CheckDiskBudget(i.server.root.Path, entry.UncompressedSize64, i.server.config.MinFreeBytes); err != nil {
		return &competition.ValidationError{Message: "磁盘剩余空间不足"}
	}
	r, err := entry.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	if closeErr != nil {
		_ = os.Remove(dst)
	}
	return closeErr
}

func (i *instanceImport) attachFiles(b *competition.InstanceBundle) error {
	cache := map[string]competition.Attachment{}
	attachments := func(names []string) ([]competition.Attachment, error) {
		result := make([]competition.Attachment, 0, len(names))
		for _, name := range names {
			a, ok := cache[name]
			if !ok {
				entry := b.Files[name]
				a.Name = path.Base(name)
				if entry.UncompressedSize64 > 0 {
					a.FileID = auth.RandomToken()
					a.Size = int64(entry.UncompressedSize64)
					dst := filepath.Join(i.server.root.Path, "uploads/attachments", a.FileID)
					if err := i.writeEntry(entry, dst); err != nil {
						return nil, err
					}
					i.paths = append(i.paths, dst)
					i.files = append(i.files, a)
				}
				cache[name] = a
			}
			result = append(result, a)
		}
		return result, nil
	}
	var err error
	if b.Question.Attachments, err = attachments(b.Config.Attachments); err != nil {
		return err
	}
	for j, p := range b.Config.Problems {
		if b.Question.Subtasks[j].Attachments, err = attachments(p.Attachments); err != nil {
			return err
		}
	}
	name := b.Config.Writeup.File
	if name == "" {
		return nil
	}
	ext := strings.ToLower(path.Ext(name))
	if ext != ".pdf" && ext != ".docx" {
		b.Warnings = append(b.Warnings, "题解 "+name+" 已保存在管理员可下载的原始 ZIP 中")
		return nil
	}
	entry := b.Files[name]
	if entry.UncompressedSize64 > 20<<20 {
		return &competition.ValidationError{Message: "题解文档超过 20 MiB"}
	}
	r, err := entry.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.Question.SolutionDocument = &competition.Attachment{Name: path.Base(name), Data: base64.StdEncoding.EncodeToString(data)}
	return nil
}

func (i *instanceImport) attachPackages(ctx context.Context, b *competition.InstanceBundle) (string, string, error) {
	groups := [][]string{b.Config.Containers}
	for _, p := range b.Config.Problems {
		groups = append(groups, p.Containers)
	}
	var pkg, digest string
	keys := map[string][]string{}
	tempDir, err := os.MkdirTemp(filepath.Join(i.server.root.Path, "temp"), "instance-packages-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tempDir)
	for _, names := range groups {
		for _, name := range names {
			if _, ok := keys[name]; ok {
				continue
			}
			if err := ctx.Err(); err != nil {
				return "", "", err
			}
			source := filepath.Join(tempDir, "source")
			if err := i.writeEntry(b.Files[name], source); err != nil {
				return "", "", err
			}
			f, err := os.Open(source)
			if err != nil {
				return "", "", err
			}
			added := filepath.Join(tempDir, "added.tar")
			m, sha, err := i.server.preparePackageFile(f, path.Base(name), added)
			f.Close()
			os.Remove(source)
			if err != nil {
				return "", "", &competition.ValidationError{Message: "容器文件 " + name + "：" + err.Error()}
			}
			offset := 0
			if pkg != "" {
				offset = len(b.Question.Environment.Services)
				m, sha, err = mergeInstancePackages(b.Question.Environment, m, pkg, added, tempDir)
				if err != nil {
					return "", "", err
				}
				os.Remove(pkg)
				os.Remove(added)
				added = filepath.Join(tempDir, "merged.tar")
			}
			pkg = filepath.Join(tempDir, "current.tar")
			if err := os.Rename(added, pkg); err != nil {
				return "", "", err
			}
			digest, b.Question.Environment = sha, m
			for _, svc := range m.Services[offset:] {
				keys[name] = append(keys[name], svc.Key)
			}
		}
	}
	// The player starts environments from a subtask. Include shared services
	// on every subtask in addition to that subtask's own packages.
	for index, p := range b.Config.Problems {
		task := &b.Question.Subtasks[index]
		for _, name := range slices.Concat(b.Config.Containers, p.Containers) {
			for _, key := range keys[name] {
				if !slices.Contains(task.ServiceKeys, key) {
					task.ServiceKeys = append(task.ServiceKeys, key)
				}
			}
		}
	}
	if pkg == "" {
		return "", "", nil
	}
	name := auth.RandomToken() + ".tar"
	dst := filepath.Join(i.server.root.Path, "uploads/packages", name)
	if err = os.Rename(pkg, dst); err != nil {
		return "", "", err
	}
	i.paths = append(i.paths, dst)
	return name, digest, nil
}

func mergeInstancePackages(base, added *environment.Manifest, basePath, addedPath, tempDir string) (*environment.Manifest, string, error) {
	merged, paths, err := environment.Merge(*base, *added)
	if err != nil {
		return nil, "", &competition.ValidationError{Message: err.Error()}
	}
	a, err := os.Open(basePath)
	if err != nil {
		return nil, "", err
	}
	defer a.Close()
	b, err := os.Open(addedPath)
	if err != nil {
		return nil, "", err
	}
	defer b.Close()
	out, err := os.Create(filepath.Join(tempDir, "merged.tar"))
	if err != nil {
		return nil, "", err
	}
	hash := sha256.New()
	err = environment.WriteMerged(io.MultiWriter(hash, out), merged, a, b, paths)
	closeErr := out.Close()
	if err != nil {
		return nil, "", err
	}
	if closeErr != nil {
		return nil, "", closeErr
	}
	return &merged, fmt.Sprintf("%x", hash.Sum(nil)), nil
}
