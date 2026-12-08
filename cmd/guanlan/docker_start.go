package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	dockerruntime "guanlan/internal/runtime"
)

func ensureDockerStarted(ctx context.Context, endpoint string) error {
	if dockerruntime.Probe(ctx, endpoint).Available {
		return nil
	}
	home, _ := os.UserHomeDir()
	command, err := dockerStartCommand(runtime.GOOS, endpoint, home)
	if err != nil {
		return err
	}
	log.Printf("正在启动本机 Docker，等待引擎就绪 (%s)", endpoint)
	output, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w %s", command[0], err, strings.TrimSpace(string(output)))
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if dockerruntime.Probe(ctx, endpoint).Available {
			log.Print("Docker 引擎已就绪")
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待 Docker 引擎 %s 就绪: %w", endpoint, ctx.Err())
		case <-ticker.C:
		}
	}
}

func dockerStartCommand(goos, endpoint, home string) ([]string, error) {
	systemSocket := endpoint == "unix:///var/run/docker.sock"
	switch goos {
	case "darwin":
		desktopSocket := "unix://" + path.Join(home, ".docker", "run", "docker.sock")
		if systemSocket || endpoint == "unix:///private/var/run/docker.sock" || (home != "" && endpoint == desktopSocket) {
			return []string{"/usr/bin/open", "-gj", "-b", "com.docker.docker"}, nil
		}
	case "linux":
		if systemSocket || endpoint == "unix:///run/docker.sock" {
			return []string{"systemctl", "--no-ask-password", "start", "docker.service"}, nil
		}
	}
	return nil, fmt.Errorf("请手动启动 %s 对应的 Docker 引擎，此端点不支持自动启动", endpoint)
}
