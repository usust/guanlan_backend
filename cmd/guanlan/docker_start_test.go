package main

import (
	"slices"
	"testing"
)

func TestDockerStartCommand(t *testing.T) {
	mac := []string{"/usr/bin/open", "-gj", "-b", "com.docker.docker"}
	linux := []string{"systemctl", "--no-ask-password", "start", "docker.service"}
	for _, tc := range []struct {
		goos, endpoint string
		want           []string
	}{
		{"darwin", "unix:///Users/test/.docker/run/docker.sock", mac},
		{"darwin", "unix:///var/run/docker.sock", mac},
		{"linux", "unix:///run/docker.sock", linux},
		{"linux", "unix:///var/run/docker.sock", linux},
		{"darwin", "unix:///run/guanlan/worker.sock", nil},
		{"linux", "unix:///run/guanlan/worker.sock", nil},
	} {
		got, err := dockerStartCommand(tc.goos, tc.endpoint, "/Users/test")
		if !slices.Equal(got, tc.want) || (err != nil) != (tc.want == nil) {
			t.Errorf("%s %s: command=%v, error=%v", tc.goos, tc.endpoint, got, err)
		}
	}
}
