package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"guanlan/internal/environment"
)

// Named engines use operator-provided Unix sockets (local or SSH-forwarded).
// The public host must route to the ports published by that engine.
func (m *Manager) NodeCount() int { return 1 + len(m.nodes) }

func (m *Manager) AddNode(name, socket, host string) error {
	if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`).MatchString(name) || name == "local" || m.nodes[name] != nil || host == "" {
		return fmt.Errorf("Docker 节点名称重复或无效：%s", name)
	}
	e, err := NewEngine(socket)
	if err != nil {
		return err
	}
	if m.nodes == nil {
		m.nodes = map[string]*Manager{}
	}
	m.nodes[name] = &Manager{Engine: e, DB: m.DB, Root: m.Root, Platform: m.Platform, PublicHost: host, probeHost: host, slots: m.slots}
	return nil
}
func (m *Manager) node(name string) *Manager {
	if name == "local" {
		return m
	}
	return m.nodes[name]
}
func (m *Manager) nodeNames() []string {
	names := []string{"local"}
	for name := range m.nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type nodeIdentity struct{ ID, Architecture string }

// Older pool records include every engine, even those skipped during verification.
// Keep native placement when a single-architecture package has a native node.
func preferNativeNodes(manifest environment.Manifest, nodes map[string]nodeIdentity) map[string]nodeIdentity {
	native := map[string]nodeIdentity{}
	for name, node := range nodes {
		if node.Architecture == manifest.Architecture {
			native[name] = node
		}
	}
	if len(native) > 0 {
		return native
	}
	return nodes
}

func (m *Manager) poolIdentity(ctx context.Context) (string, map[string]nodeIdentity, error) {
	identities := map[string]nodeIdentity{}
	seen := map[string]bool{}
	for _, name := range m.nodeNames() {
		h, err := m.node(name).Engine.host(ctx)
		if err != nil {
			return "", nil, fmt.Errorf("节点 %s: %w", name, err)
		}
		if seen[h.ID] {
			return "", nil, fmt.Errorf("多个节点指向同一 Docker Engine")
		}
		seen[h.ID] = true
		identities[name] = nodeIdentity{h.ID, h.Architecture}
	}
	if len(m.nodes) == 0 {
		return identities["local"].ID, identities, nil
	}
	b, err := json.Marshal(identities)
	return string(b), identities, err
}
func (m *Manager) VerificationIdentity(ctx context.Context) (string, error) {
	id, _, err := m.poolIdentity(ctx)
	return id, err
}
func nodePrefix(name, engine string) string {
	sum := sha256.Sum256([]byte(engine))
	return fmt.Sprintf("%s.%x.", name, sum[:12])
}

// Instance IDs persist the owner and engine identity alongside the random token.
// IDs created before node pools existed always belong to the original local socket.
func (m *Manager) owner(ctx context.Context, id string) (*Manager, error) {
	name, _, bound := strings.Cut(id, ".")
	if !bound {
		return m, nil
	}
	n := m.node(name)
	if n == nil {
		return nil, fmt.Errorf("实例所属节点 %s 未配置", name)
	}
	engine, err := n.Engine.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(id, nodePrefix(name, engine)) {
		return nil, fmt.Errorf("节点 %s 的 Docker Engine 已变化", name)
	}
	return n, nil
}
func (m *Manager) selectNode(ctx context.Context, manifest environment.Manifest, verification string) (*Manager, string, error) {
	if len(m.nodes) == 0 && !strings.HasPrefix(verification, "{") {
		return m, "", nil
	}
	verified := map[string]nodeIdentity{}
	if strings.HasPrefix(verification, "{") {
		if err := json.Unmarshal([]byte(verification), &verified); err != nil {
			return nil, "", err
		}
	} else {
		verified["local"] = nodeIdentity{ID: verification}
	}
	verified = preferNativeNodes(manifest, verified)
	var chosen *Manager
	var prefix string
	min := -1
	var issues error
	for _, name := range m.nodeNames() {
		v, ok := verified[name]
		if !ok {
			continue
		}
		n := m.node(name)
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		h, err := n.Engine.host(probe)
		cancel()
		if err != nil {
			issues = errors.Join(issues, fmt.Errorf("节点 %s: %w", name, err))
			continue
		}
		if v.ID != h.ID || (v.Architecture != "" && v.Architecture != h.Architecture) {
			continue
		}
		if _, err = manifest.ForArchitecture(h.Architecture); err != nil {
			continue
		}
		p := nodePrefix(name, h.ID)
		var count int
		if err = m.DB.QueryRowContext(ctx, `SELECT count(*) FROM runtime_instances WHERE id GLOB ? OR (?='local' AND instr(id,'.')=0)`, p+"*", name).Scan(&count); err != nil {
			return nil, "", err
		}
		if min < 0 || count < min {
			chosen, prefix, min = n, p, count
		}
	}
	if chosen == nil {
		return nil, "", errors.Join(fmt.Errorf("没有通过验收且可用的 %s 节点", manifest.Architecture), issues)
	}
	return chosen, prefix, nil
}
