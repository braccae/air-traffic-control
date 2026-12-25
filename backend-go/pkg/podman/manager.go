package podman

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/types"
)

// CommandRunner abstracts remote command execution (implemented by *ssh.ClientManager)
type CommandRunner interface {
	RunCommand(cfg ssh.Config, command string) (string, error)
}

type Manager struct {
	sshMgr CommandRunner
	cfg    ssh.Config
}

func NewManager(sshMgr CommandRunner, cfg ssh.Config) *Manager {
	return &Manager{
		sshMgr: sshMgr,
		cfg:    cfg,
	}
}

const (
	// RootSocketPath is the standard system/rootful Podman API socket.
	RootSocketPath = "/run/podman/podman.sock"
	maxPodmanUID   = int64(4294967294)
)

var (
	podmanNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	podmanUserPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$`)
	podmanActions     = map[string]bool{"start": true, "stop": true, "restart": true, "pause": true, "unpause": true, "inspect": true}
)

func validatePodmanName(name string) error {
	if !podmanNamePattern.MatchString(name) {
		return fmt.Errorf("invalid podman name %q", name)
	}
	return nil
}

func validatePodmanAction(action string) error {
	if !podmanActions[action] {
		return fmt.Errorf("invalid podman action %q", action)
	}
	return nil
}

func validatePodmanUser(user string, uid int) error {
	if !podmanUserPattern.MatchString(user) {
		return fmt.Errorf("invalid podman user %q", user)
	}
	if uid < 0 || int64(uid) > maxPodmanUID {
		return fmt.Errorf("invalid podman uid %d", uid)
	}
	return nil
}

// RootlessSocketPath returns the rootless Podman API socket path for a given UID.
func RootlessSocketPath(uid int) string {
	return fmt.Sprintf("/run/user/%d/podman/podman.sock", uid)
}

// RootSocketOrCLICommand builds a command that queries the rootful Podman socket
// (/run/podman/podman.sock) via the Libpod HTTP API (`http://d/v4.0.0/libpod/...`)
// first using the AGENTS.md §3 privilege escalation chain
// (run0 --background=no -> sudo -n -> doas -n -> direct), falling back to the
// native podman CLI with the same escalation chain if the socket is unavailable.
func RootSocketOrCLICommand(socketEndpoint string, cliCmd string) string {
	sockURL := fmt.Sprintf("http://d%s", socketEndpoint)
	const curlBase = "curl -s --unix-socket " + RootSocketPath
	return fmt.Sprintf(
		"run0 --background=no %s %q 2>/dev/null || "+
			"sudo -n %s %q 2>/dev/null || "+
			"doas -n %s %q 2>/dev/null || "+
			"%s %q 2>/dev/null || "+
			"run0 --background=no %s 2>/dev/null || "+
			"sudo -n %s 2>/dev/null || "+
			"doas -n %s 2>/dev/null || "+
			"%s",
		curlBase, sockURL,
		curlBase, sockURL,
		curlBase, sockURL,
		curlBase, sockURL,
		cliCmd,
		cliCmd,
		cliCmd,
		cliCmd,
	)
}

// UserSocketOrCLICommand builds a command that queries a rootless user's Podman socket
// (/run/user/<uid>/podman/podman.sock) via the Libpod HTTP API (`http://d/v4.0.0/libpod/...`)
// while elevated to root first (run0 --background=no -> sudo -n -> doas -n) — because
// root can directly read/write all `/run/user/<uid>/podman/podman.sock` sockets —
// then user-session curl, falling back to the native podman CLI if the socket is unavailable.
func UserSocketOrCLICommand(user string, uid int, socketEndpoint string, cliCmd string) string {
	sockPath := RootlessSocketPath(uid)
	sockURL := fmt.Sprintf("http://d%s", socketEndpoint)
	curlBase := "curl -s --unix-socket " + sockPath
	return fmt.Sprintf(
		"run0 --background=no %s %q 2>/dev/null || "+
			"sudo -n %s %q 2>/dev/null || "+
			"doas -n %s %q 2>/dev/null || "+
			"run0 --background=no --user %s %s %q 2>/dev/null || "+
			"(cd / && sudo -n -u %s %s %q 2>/dev/null) || "+
			"(cd / && doas -n --user %s %s %q 2>/dev/null) || "+
			"%s %q 2>/dev/null || "+
			"run0 --background=no --user %s %s 2>/dev/null || "+
			"(cd / && sudo -n -u %s XDG_RUNTIME_DIR=/run/user/%d %s 2>/dev/null) || "+
			"(cd / && doas -n --user %s XDG_RUNTIME_DIR=/run/user/%d %s 2>/dev/null) || "+
			"(cd / && doas -u %s XDG_RUNTIME_DIR=/run/user/%d %s 2>/dev/null) || "+
			"su - %s -s /bin/sh -c \"XDG_RUNTIME_DIR=/run/user/%d %s\" 2>/dev/null || "+
			"XDG_RUNTIME_DIR=/run/user/%d %s",
		curlBase, sockURL,
		curlBase, sockURL,
		curlBase, sockURL,
		user, curlBase, sockURL,
		user, curlBase, sockURL,
		user, curlBase, sockURL,
		curlBase, sockURL,
		user, cliCmd,
		user, uid, cliCmd,
		user, uid, cliCmd,
		user, uid, cliCmd,
		user, uid, cliCmd,
		uid, cliCmd,
	)
}

var podmanProcessSignatures = []string{
	"podman",
	"conmon",
	"catatonit",
	"pasta",
	"slirp4netns",
	"aardvark-dns",
	"rootlessport",
	"fuse-overlayfs",
	"crun",
}

func isPodmanProcess(cmdline string) bool {
	lower := strings.ToLower(cmdline)
	for _, sig := range podmanProcessSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

// ProbeUnprivilegedUsers discovers unprivileged (non-root) users running Podman containers
func (m *Manager) ProbeUnprivilegedUsers() ([]types.UnprivilegedPodmanUser, error) {
	psOut, err := m.sshMgr.RunCommand(m.cfg, "ps -eo uid,user:32,args --no-headers")
	if err != nil {
		return nil, fmt.Errorf("failed to probe process table: %w", err)
	}

	passwdOut, _ := m.sshMgr.RunCommand(m.cfg, "cat /etc/passwd")
	subuidOut, _ := m.sshMgr.RunCommand(m.cfg, "cat /etc/subuid")
	lingerOut, _ := m.sshMgr.RunCommand(m.cfg, "ls -1 /var/lib/systemd/linger 2>/dev/null || true")
	runUserOut, _ := m.sshMgr.RunCommand(m.cfg, "run0 --background=no sh -c 'ls -1d /run/user/*/podman/podman.sock /run/user/*/libpod /run/user/*/podman /run/user/*/containers 2>/dev/null' 2>/dev/null || sudo -n sh -c 'ls -1d /run/user/*/podman/podman.sock /run/user/*/libpod /run/user/*/podman /run/user/*/containers 2>/dev/null' 2>/dev/null || doas -n sh -c 'ls -1d /run/user/*/podman/podman.sock /run/user/*/libpod /run/user/*/podman /run/user/*/containers 2>/dev/null' 2>/dev/null || ls -1d /run/user/*/podman/podman.sock /run/user/*/libpod /run/user/*/podman /run/user/*/containers 2>/dev/null || true")

	candidates := make(map[string]*types.UnprivilegedPodmanUser)

	// Parse /etc/passwd for UID/GID/HomeDir lookup
	passwdByUser := make(map[string]types.UnprivilegedPodmanUser)
	passwdByUID := make(map[int]types.UnprivilegedPodmanUser)
	for _, line := range strings.Split(passwdOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 6 {
			continue
		}
		user := parts[0]
		uid, err := strconv.Atoi(parts[2])
		if err != nil || uid == 0 {
			continue
		}
		gid, _ := strconv.Atoi(parts[3])
		home := parts[5]
		entry := types.UnprivilegedPodmanUser{
			User:    user,
			UID:     uid,
			GID:     gid,
			HomeDir: home,
		}
		passwdByUser[user] = entry
		passwdByUID[uid] = entry
	}

	// Parse /etc/subuid for rootless namespace mappings.
	subuidByUser := make(map[string]string)
	for _, line := range strings.Split(subuidOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) >= 3 {
			user := parts[0]
			if user == "root" {
				continue
			}
			subuidByUser[user] = parts[1] + ":" + parts[2]
		}
	}

	// Parse linger directory
	lingerUsers := make(map[string]bool)
	for _, line := range strings.Split(lingerOut, "\n") {
		user := strings.TrimSpace(line)
		if user != "" && user != "root" {
			lingerUsers[user] = true
			if c, ok := candidates[user]; ok {
				c.Linger = true
			} else if pw, ok := passwdByUser[user]; ok {
				u := pw
				u.Linger = true
				candidates[user] = &u
			}
		}
	}

	// Parse /run/user/<uid>/* runtime directories and sockets (even if user is not in /etc/passwd)
	for _, line := range strings.Split(runUserOut, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "/run/user/") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(line, "/run/user/"), "/")
		if len(parts) == 0 {
			continue
		}
		uid, err := strconv.Atoi(parts[0])
		if err != nil || uid == 0 {
			continue
		}
		if pw, ok := passwdByUID[uid]; ok {
			if _, exists := candidates[pw.User]; !exists {
				u := pw
				u.SubUIDRange = subuidByUser[pw.User]
				u.Linger = lingerUsers[pw.User]
				candidates[pw.User] = &u
			}
		} else {
			uidUser := strconv.Itoa(uid)
			if _, exists := candidates[uidUser]; !exists {
				candidates[uidUser] = &types.UnprivilegedPodmanUser{
					User: uidUser,
					UID:  uid,
				}
			}
		}
	}

	// Parse ps output for active Podman runtime processes owned by unprivileged users (uid > 0)
	for _, line := range strings.Split(psOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		uid, err := strconv.Atoi(fields[0])
		if err != nil || uid == 0 {
			continue
		}
		user := fields[1]
		if pw, ok := passwdByUID[uid]; ok {
			user = pw.User
		}
		if user == "root" {
			continue
		}
		args := strings.Join(fields[2:], " ")
		if !isPodmanProcess(args) {
			continue
		}

		c, exists := candidates[user]
		if !exists {
			if pw, ok := passwdByUser[user]; ok {
				u := pw
				c = &u
			} else {
				c = &types.UnprivilegedPodmanUser{
					User: user,
					UID:  uid,
				}
			}
			c.SubUIDRange = subuidByUser[user]
			c.Linger = lingerUsers[user]
			candidates[user] = c
		}
		if c.UID == 0 {
			c.UID = uid
		}
		c.ActiveProcesses = append(c.ActiveProcesses, args)
	}

	// Deterministic order of candidates
	var usernames []string
	for u := range candidates {
		usernames = append(usernames, u)
	}
	sort.Strings(usernames)

	var activeUsers []types.UnprivilegedPodmanUser
	for _, username := range usernames {
		cand := candidates[username]
		if cand.UID == 0 {
			if pw, ok := passwdByUser[username]; ok {
				cand.UID = pw.UID
				cand.GID = pw.GID
				cand.HomeDir = pw.HomeDir
			}
		}
		if cand.UID == 0 || cand.User == "root" || validatePodmanUser(cand.User, cand.UID) != nil {
			continue
		}
		cand.Linger = lingerUsers[username]
		if cand.SubUIDRange == "" {
			cand.SubUIDRange = subuidByUser[username]
		}

		containers, err := m.listUserContainers(cand.User, cand.UID)
		if err != nil || len(containers) == 0 {
			if fallback := extractContainersFromProcesses(cand.ActiveProcesses, cand.User, cand.UID); len(fallback) > 0 {
				containers = fallback
			}
		}
		if len(containers) > 0 {
			if stats, sErr := m.CollectStats(cand.User, cand.UID); sErr == nil && len(stats) > 0 {
				EnrichContainersWithStats(containers, stats)
			}
		}

		var pods []types.PodmanPod
		if len(containers) > 0 || len(cand.ActiveProcesses) > 0 {
			pods, _ = m.listUserPods(cand.User, cand.UID)
		}
		pods = groupAndSynthesizePods(containers, pods, cand.User, cand.UID)

		if len(containers) > 0 || len(pods) > 0 {
			cand.Containers = containers
			cand.Pods = pods
			activeUsers = append(activeUsers, *cand)
		}
	}

	return activeUsers, nil
}

// groupAndSynthesizePods matches containers to existing pods and synthesizes
// missing pod entries when containers carry a Pod/PodName field from the
// Libpod `/v4.0.0/libpod/containers/json?all=true` response even if `pods/json`
// was empty or failed.
func groupAndSynthesizePods(containers []types.PodmanContainer, existingPods []types.PodmanPod, user string, uid int) []types.PodmanPod {
	pods := make([]types.PodmanPod, len(existingPods))
	copy(pods, existingPods)

	for _, c := range containers {
		podID := strings.TrimSpace(c.PodID)
		podName := strings.TrimSpace(c.PodName)
		if podID == "" && podName == "" {
			continue
		}
		found := false
		for i := range pods {
			if matchesPod(c, pods[i]) {
				found = true
				break
			}
		}
		if !found {
			id := podID
			if id == "" {
				id = podName
			}
			name := podName
			if name == "" {
				name = podID
			}
			pods = append(pods, types.PodmanPod{
				ID:       id,
				Name:     name,
				Status:   "Running",
				Ports:    c.Ports,
				User:     user,
				UID:      uid,
				Rootless: uid != 0,
			})
		}
	}

	for pi := range pods {
		p := &pods[pi]
		var podContainers []types.PodmanContainer
		runningCount := 0
		for _, c := range containers {
			if matchesPod(c, *p) {
				podContainers = append(podContainers, c)
				st := strings.ToLower(c.Status)
				if strings.Contains(st, "running") || strings.HasPrefix(st, "up ") {
					runningCount++
				}
				if p.Ports == "" && c.Ports != "" {
					p.Ports = c.Ports
				}
			}
		}
		p.Containers = podContainers
		p.ContainersRunningCount = runningCount
		p.TotalCPU, p.TotalMemory = computePodTotals(podContainers)
		p.TotalRam = p.TotalMemory
	}

	return pods
}

func extractContainersFromProcesses(processes []string, user string, uid int) []types.PodmanContainer {
	var containers []types.PodmanContainer
	seen := make(map[string]bool)

	for _, proc := range processes {
		lower := strings.ToLower(proc)
		if !strings.Contains(lower, "conmon") {
			continue
		}
		tokens := strings.Fields(proc)
		var cid, cname string
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			switch {
			case (tok == "-c" || tok == "--cid") && i+1 < len(tokens):
				cid = tokens[i+1]
				i++
			case strings.HasPrefix(tok, "--cid="):
				cid = strings.TrimPrefix(tok, "--cid=")
			case strings.HasPrefix(tok, "-c") && len(tok) > 2 && !strings.HasPrefix(tok, "--"):
				cid = tok[2:]
			case (tok == "-n" || tok == "--name") && i+1 < len(tokens):
				cname = tokens[i+1]
				i++
			case strings.HasPrefix(tok, "--name="):
				cname = strings.TrimPrefix(tok, "--name=")
			case strings.HasPrefix(tok, "-n") && len(tok) > 2 && !strings.HasPrefix(tok, "--"):
				cname = tok[2:]
			}
		}
		if cid == "" && cname == "" {
			continue
		}
		if cid == "" {
			cid = cname
		}
		if cname == "" {
			cname = cid
		}
		if seen[cid] {
			continue
		}
		seen[cid] = true
		containers = append(containers, types.PodmanContainer{
			ID:       cid,
			Name:     cname,
			Image:    cname + ":latest",
			Status:   "Running",
			User:     user,
			UID:      uid,
			Rootless: uid != 0,
		})
	}
	return containers
}

// FormatLibpodPorts formats the `Ports` field from a Libpod container or pod JSON object
// (supporting both Libpod port mappings `host_ip:host_port->container_port/protocol`,
// Docker-style `PublicPort`/`PrivatePort`, and plain strings).
func FormatLibpodPorts(rawPorts any) string {
	switch v := rawPorts.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		var parts []string
		seen := make(map[string]bool)
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				if s, okStr := item.(string); okStr && strings.TrimSpace(s) != "" {
					s = strings.TrimSpace(s)
					if !seen[s] {
						seen[s] = true
						parts = append(parts, s)
					}
				}
				continue
			}
			hostIP := firstStr(m, "host_ip", "HostIP", "IP")
			proto := firstStr(m, "protocol", "Protocol", "Type")
			if proto == "" {
				proto = "tcp"
			}
			hostPort := firstInt(m, "host_port", "HostPort", "PublicPort")
			containerPort := firstInt(m, "container_port", "ContainerPort", "PrivatePort")
			var formatted string
			if hostPort > 0 && containerPort > 0 {
				if hostIP != "" {
					formatted = fmt.Sprintf("%s:%d->%d/%s", hostIP, hostPort, containerPort, proto)
				} else {
					formatted = fmt.Sprintf("%d->%d/%s", hostPort, containerPort, proto)
				}
			} else if containerPort > 0 {
				formatted = fmt.Sprintf("%d/%s", containerPort, proto)
			} else if hostPort > 0 {
				formatted = fmt.Sprintf("%d/%s", hostPort, proto)
			}
			if formatted != "" && !seen[formatted] {
				seen[formatted] = true
				parts = append(parts, formatted)
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if val, ok := m[k]; ok {
			if s, okStr := val.(string); okStr && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if val, ok := m[k]; ok {
			switch n := val.(type) {
			case float64:
				if int(n) > 0 {
					return int(n)
				}
			case int:
				if n > 0 {
					return n
				}
			case string:
				if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && i > 0 {
					return i
				}
			}
		}
	}
	return 0
}

func parseContainersJSON(out string, user string, uid int) ([]types.PodmanContainer, error) {
	out = strings.TrimSpace(out)
	if out == "" || out == "null" {
		return nil, nil
	}

	var rawContainers []struct {
		ID        string            `json:"Id"`
		IdAlt     string            `json:"ID"`
		IdAlt2    string            `json:"id"`
		Names     interface{}       `json:"Names"`
		Image     string            `json:"Image"`
		ImageName string            `json:"ImageName"`
		State     string            `json:"State"`
		Status    string            `json:"Status"`
		Pod       string            `json:"Pod"`
		PodName   string            `json:"PodName"`
		PodId     string            `json:"PodId"`
		IsInfra   bool              `json:"IsInfra"`
		Ports     interface{}       `json:"Ports"`
		Labels    map[string]string `json:"Labels"`
	}

	if err := json.Unmarshal([]byte(out), &rawContainers); err != nil {
		return nil, fmt.Errorf("failed to parse containers json for user %s: %w", user, err)
	}

	var containers []types.PodmanContainer
	for _, rc := range rawContainers {
		cid := rc.ID
		if cid == "" {
			cid = rc.IdAlt
		}
		if cid == "" {
			cid = rc.IdAlt2
		}

		name := cid
		switch v := rc.Names.(type) {
		case []interface{}:
			if len(v) > 0 {
				if s, ok := v[0].(string); ok {
					name = strings.TrimPrefix(s, "/")
				}
			}
		case string:
			if v != "" {
				name = strings.TrimPrefix(v, "/")
			}
		}

		image := rc.Image
		if image == "" {
			image = rc.ImageName
		}

		status := rc.Status
		if status == "" {
			status = rc.State
		} else if rc.State != "" && !strings.Contains(strings.ToLower(status), strings.ToLower(rc.State)) && !strings.HasPrefix(strings.ToLower(status), "up ") && !strings.HasPrefix(strings.ToLower(status), "exited") {
			// Libpod socket API sets State="running" and Status="healthy" (or empty); combine so status reflects running state.
			status = fmt.Sprintf("%s (%s)", rc.State, status)
		}

		nameLower := strings.ToLower(name)
		imgLower := strings.ToLower(image)
		if rc.IsInfra || strings.Contains(nameLower, "pause") || strings.HasSuffix(nameLower, "-infra") || strings.Contains(imgLower, "pause") || strings.Contains(imgLower, "podman-pause") {
			continue
		}

		podID := rc.Pod
		if podID == "" {
			podID = rc.PodId
		}
		podName := rc.PodName

		var composeProject, composeService, composeConfigFiles string
		if rc.Labels != nil {
			composeProject = strings.TrimSpace(rc.Labels["com.docker.compose.project"])
			if composeProject == "" {
				composeProject = strings.TrimSpace(rc.Labels["io.podman.compose.project"])
			}
			composeService = strings.TrimSpace(rc.Labels["com.docker.compose.service"])
			composeConfigFiles = strings.TrimSpace(rc.Labels["com.docker.compose.project.config_files"])
		}

		containers = append(containers, types.PodmanContainer{
			ID:                 cid,
			PodID:              podID,
			PodName:            podName,
			Name:               name,
			Image:              image,
			Status:             status,
			Ports:              FormatLibpodPorts(rc.Ports),
			User:               user,
			UID:                uid,
			Rootless:           uid != 0,
			ComposeProject:     composeProject,
			ComposeService:     composeService,
			ComposeConfigFiles: composeConfigFiles,
		})
	}
	return containers, nil
}

// RegistryFromReference derives the registry host from a repository reference
// such as a repo tag or a repo digest. It is only ever fed those - never the
// bare `Digest` field, whose `sha256:...` form has no repository.
//
// A reference with no slash is a bare repository name (`nginx:latest`) and
// belongs to docker.io. A first component containing a dot or a colon (or the
// literal `localhost`) is the registry host; `index.docker.io` is normalized to
// `docker.io`. Everything else (`library/nginx`, `a/b/c`) is docker.io.
func RegistryFromReference(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == "<none>" {
		return ""
	}
	if at := strings.Index(ref, "@"); at >= 0 {
		ref = strings.TrimSpace(ref[:at])
		if ref == "" {
			return ""
		}
	}
	first, _, hasSlash := strings.Cut(ref, "/")
	if !hasSlash {
		return "docker.io"
	}
	first = strings.ToLower(first)
	if first == "localhost" || strings.Contains(first, ".") || strings.Contains(first, ":") {
		if first == "index.docker.io" {
			return "docker.io"
		}
		return first
	}
	return "docker.io"
}

// normalizeImageRefs trims each reference, drops empty and `<none>` entries and
// removes duplicates while preserving first-seen order.
func normalizeImageRefs(refs ...string) []string {
	var out []string
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		trimmed := strings.TrimSpace(ref)
		if trimmed == "" || trimmed == "<none>" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// parseImagesJSON parses the Podman images JSON payload (Libpod socket
// `/v4.0.0/libpod/images/json` or CLI `podman images --format json`) for a
// single image store. It is tolerant of the field name variants and of
// numeric-string sizes, and skips rows without an ID instead of failing.
//
// The socket API emits RepoTags while the CLI emits Names (and no RepoTags), so
// all three tag sources are accepted; a Repository+Tag pair is used when both
// are present. Repo digests are kept for provenance display.
func parseImagesJSON(out string, user string, uid int) ([]types.PodmanImage, error) {
	out = strings.TrimSpace(out)
	if out == "" || out == "null" {
		return nil, nil
	}

	var rawImages []struct {
		ID          string          `json:"Id"`
		IdAlt       string          `json:"ID"`
		IdAlt2      string          `json:"id"`
		RepoTags    []string        `json:"RepoTags"`
		Names       []string        `json:"Names"`
		Repository  string          `json:"Repository"`
		Tag         string          `json:"Tag"`
		RepoDigests []string        `json:"RepoDigests"`
		Digest      string          `json:"Digest"`
		Size        json.RawMessage `json:"Size"`
	}

	if err := json.Unmarshal([]byte(out), &rawImages); err != nil {
		return nil, fmt.Errorf("failed to parse images json for user %s: %w", user, err)
	}

	var images []types.PodmanImage
	for _, ri := range rawImages {
		id := ri.ID
		if id == "" {
			id = ri.IdAlt
		}
		if id == "" {
			id = ri.IdAlt2
		}
		if id == "" {
			continue
		}

		refs := make([]string, 0, len(ri.RepoTags)+len(ri.Names)+1)
		refs = append(refs, ri.RepoTags...)
		refs = append(refs, ri.Names...)
		repository := strings.TrimSpace(ri.Repository)
		tag := strings.TrimSpace(ri.Tag)
		if repository != "" && repository != "<none>" && tag != "" && tag != "<none>" {
			refs = append(refs, repository+":"+tag)
		}
		tags := normalizeImageRefs(refs...)
		repoDigests := normalizeImageRefs(ri.RepoDigests...)

		digest := strings.TrimSpace(ri.Digest)
		if digest == "<none>" {
			digest = ""
		}

		registry := ""
		if len(repoDigests) > 0 {
			registry = RegistryFromReference(repoDigests[0])
		}
		if registry == "" && len(tags) > 0 {
			registry = RegistryFromReference(tags[0])
		}

		images = append(images, types.PodmanImage{
			ID:          id,
			RepoTags:    tags,
			RepoDigests: repoDigests,
			Digest:      digest,
			Registry:    registry,
			Size:        parseImageSize(ri.Size),
			Dangling:    len(tags) == 0,
			User:        user,
			UID:         uid,
			Rootless:    uid != 0,
		})
	}
	return images, nil
}

// parseImageSize decodes a Podman image `Size` value, which is a JSON number
// over the Libpod API but a numeric string in some CLI versions.
func parseImageSize(raw json.RawMessage) int64 {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		return int64(num)
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		str = strings.TrimSpace(str)
		if v, err := strconv.ParseInt(str, 10, 64); err == nil {
			return v
		}
		if v, err := strconv.ParseFloat(str, 64); err == nil {
			return int64(v)
		}
	}
	return 0
}

// parseHistoryCreated decodes a history `Created` value: Podman's CLI emits a
// timestamp string while Docker-compatible payloads use a numeric Unix time.
func parseHistoryCreated(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return strings.TrimSpace(str)
	}
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		return num.String()
	}
	return ""
}

// imageRefPattern is the only shape allowed into an image history command:
// image IDs (hex), names/tags and sha256: digests. Anything else is rejected
// before it can reach a shell string.
var imageRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._/@-]*$`)

// validateImageRef trims and validates an image reference for command use.
func validateImageRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("image reference is required")
	}
	if !imageRefPattern.MatchString(ref) {
		return "", fmt.Errorf("invalid image reference %q", ref)
	}
	return ref, nil
}

// parseImageHistoryJSON parses the Podman image history payload (Libpod socket
// `/v4.0.0/libpod/images/<id>/history` or CLI `podman image history --format
// json`) for one image. It accepts the Id/ID/id field variants, trims strings,
// decodes Size through parseImageSize and skips rows without an ID, preserving
// input order.
func parseImageHistoryJSON(out string) ([]types.PodmanImageLayer, error) {
	out = strings.TrimSpace(out)
	if out == "" || out == "null" {
		return nil, nil
	}

	var rawLayers []struct {
		ID        string          `json:"Id"`
		IDAlt     string          `json:"ID"`
		IDAlt2    string          `json:"id"`
		Created   json.RawMessage `json:"Created"`
		CreatedBy string          `json:"CreatedBy"`
		Size      json.RawMessage `json:"Size"`
		Comment   string          `json:"Comment"`
	}

	if err := json.Unmarshal([]byte(out), &rawLayers); err != nil {
		return nil, fmt.Errorf("failed to parse image history json: %w", err)
	}

	var layers []types.PodmanImageLayer
	for _, rl := range rawLayers {
		id := rl.ID
		if id == "" {
			id = rl.IDAlt
		}
		if id == "" {
			id = rl.IDAlt2
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		layers = append(layers, types.PodmanImageLayer{
			ID:        id,
			Created:   parseHistoryCreated(rl.Created),
			CreatedBy: strings.TrimSpace(rl.CreatedBy),
			Size:      parseImageSize(rl.Size),
			Comment:   strings.TrimSpace(rl.Comment),
		})
	}
	return layers, nil
}

// SelectImagesForHistory returns at most max images for layer collection,
// ordered by size descending then ID ascending. The input slice is not
// modified, and max <= 0 (or no images) returns nil.
func SelectImagesForHistory(images []types.PodmanImage, max int) []types.PodmanImage {
	if max <= 0 || len(images) == 0 {
		return nil
	}
	ordered := make([]types.PodmanImage, len(images))
	copy(ordered, images)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Size != ordered[j].Size {
			return ordered[i].Size > ordered[j].Size
		}
		return ordered[i].ID < ordered[j].ID
	})
	if len(ordered) > max {
		ordered = ordered[:max]
	}
	return ordered
}

func matchesPod(c types.PodmanContainer, p types.PodmanPod) bool {
	podID := strings.TrimSpace(c.PodID)
	podName := strings.TrimSpace(c.PodName)
	pID := strings.TrimSpace(p.ID)
	pName := strings.TrimSpace(p.Name)

	if podID != "" {
		if podID == pID || podID == pName {
			return true
		}
		if pID != "" && (strings.HasPrefix(podID, pID) || strings.HasPrefix(pID, podID)) {
			return true
		}
	}
	if podName != "" {
		if podName == pName || podName == pID {
			return true
		}
		cleanName := strings.TrimSpace(strings.TrimPrefix(pName, "pod:"))
		cleanPodName := strings.TrimSpace(strings.TrimPrefix(podName, "pod:"))
		if cleanPodName != "" && cleanPodName == cleanName {
			return true
		}
	}
	return false
}

func computePodTotals(containers []types.PodmanContainer) (string, string) {
	var totalCPU float64
	var totalMemBytes float64
	var hasCPU, hasMem bool

	for _, c := range containers {
		if c.CPU != "" {
			trimmed := strings.TrimSpace(strings.TrimSuffix(c.CPU, "%"))
			if val, err := strconv.ParseFloat(trimmed, 64); err == nil {
				totalCPU += val
				hasCPU = true
			}
		}
		if c.Memory != "" {
			bytes := parseMemStringToBytes(c.Memory)
			if bytes > 0 {
				totalMemBytes += bytes
				hasMem = true
			}
		}
	}

	cpuStr := ""
	if hasCPU {
		cpuStr = fmt.Sprintf("%.2f%%", totalCPU)
	}

	memStr := ""
	if hasMem {
		if totalMemBytes >= 1024*1024*1024 {
			memStr = fmt.Sprintf("%.2f GiB", totalMemBytes/(1024*1024*1024))
		} else if totalMemBytes >= 1024*1024 {
			memStr = fmt.Sprintf("%.1f MiB", totalMemBytes/(1024*1024))
		} else if totalMemBytes >= 1024 {
			memStr = fmt.Sprintf("%.0f KiB", totalMemBytes/1024)
		} else {
			memStr = fmt.Sprintf("%.0f B", totalMemBytes)
		}
	}

	return cpuStr, memStr
}

func parseMemStringToBytes(mem string) float64 {
	mem = strings.TrimSpace(mem)
	if idx := strings.Index(mem, "/"); idx != -1 {
		mem = strings.TrimSpace(mem[:idx])
	}
	var multiplier float64 = 1
	var numStr string

	for i, ch := range mem {
		if (ch >= '0' && ch <= '9') || ch == '.' {
			continue
		}
		numStr = strings.TrimSpace(mem[:i])
		unit := strings.ToLower(strings.TrimSpace(mem[i:]))
		switch {
		case strings.HasPrefix(unit, "g"):
			multiplier = 1024 * 1024 * 1024
		case strings.HasPrefix(unit, "m"):
			multiplier = 1024 * 1024
		case strings.HasPrefix(unit, "k"):
			multiplier = 1024
		case strings.HasPrefix(unit, "b"):
			multiplier = 1
		}
		break
	}
	if numStr == "" {
		numStr = mem
	}
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0
	}
	return val * multiplier
}

func (m *Manager) listUserContainers(user string, uid int) ([]types.PodmanContainer, error) {
	if err := validatePodmanUser(user, uid); err != nil {
		return nil, err
	}
	cmd := UserSocketOrCLICommand(user, uid, "/v4.0.0/libpod/containers/json?all=true", "podman ps --format json")
	out, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err != nil {
		suCmd := fmt.Sprintf("su - %s -s /bin/sh -c \"XDG_RUNTIME_DIR=/run/user/%d podman ps --format json\"", user, uid)
		out, err = m.sshMgr.RunCommand(m.cfg, suCmd)
		if err != nil {
			directCmd := fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d podman ps --format json", uid)
			out, err = m.sshMgr.RunCommand(m.cfg, directCmd)
			if err != nil {
				return nil, err
			}
		}
	}
	return parseContainersJSON(out, user, uid)
}

func (m *Manager) listUserPods(user string, uid int) ([]types.PodmanPod, error) {
	if err := validatePodmanUser(user, uid); err != nil {
		return nil, err
	}
	cmd := UserSocketOrCLICommand(user, uid, "/v4.0.0/libpod/pods/json", "podman pod ps --format json")
	out, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err != nil {
		suCmd := fmt.Sprintf("su - %s -s /bin/sh -c \"XDG_RUNTIME_DIR=/run/user/%d podman pod ps --format json\"", user, uid)
		out, err = m.sshMgr.RunCommand(m.cfg, suCmd)
		if err != nil {
			directCmd := fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d podman pod ps --format json", uid)
			out, err = m.sshMgr.RunCommand(m.cfg, directCmd)
			if err != nil {
				return nil, err
			}
		}
	}

	out = strings.TrimSpace(out)
	if out == "" || out == "null" {
		return nil, nil
	}

	var rawPods []struct {
		ID     string `json:"Id"`
		IdAlt  string `json:"ID"`
		IdAlt2 string `json:"id"`
		Name   string `json:"Name"`
		Status string `json:"Status"`
	}

	if err := json.Unmarshal([]byte(out), &rawPods); err != nil {
		return nil, fmt.Errorf("failed to parse pods json for user %s: %w", user, err)
	}

	var pods []types.PodmanPod
	for _, rp := range rawPods {
		pid := rp.ID
		if pid == "" {
			pid = rp.IdAlt
		}
		if pid == "" {
			pid = rp.IdAlt2
		}
		pods = append(pods, types.PodmanPod{
			ID:       pid,
			Name:     rp.Name,
			Status:   rp.Status,
			User:     user,
			UID:      uid,
			Rootless: uid != 0,
		})
	}
	return pods, nil
}

// listUserImages lists the images of one unprivileged user's rootless store,
// falling back to the `su` and direct `XDG_RUNTIME_DIR` CLI invocations the same
// way listUserContainers does.
func (m *Manager) listUserImages(user string, uid int) ([]types.PodmanImage, error) {
	if err := validatePodmanUser(user, uid); err != nil {
		return nil, err
	}
	cmd := UserSocketOrCLICommand(user, uid, "/v4.0.0/libpod/images/json", "podman images --format json")
	out, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err != nil {
		suCmd := fmt.Sprintf("su - %s -s /bin/sh -c \"XDG_RUNTIME_DIR=/run/user/%d podman images --format json\"", user, uid)
		out, err = m.sshMgr.RunCommand(m.cfg, suCmd)
		if err != nil {
			directCmd := fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d podman images --format json", uid)
			out, err = m.sshMgr.RunCommand(m.cfg, directCmd)
			if err != nil {
				return nil, err
			}
		}
	}
	return parseImagesJSON(out, user, uid)
}

// imageHistoryCommands returns the Libpod socket endpoint and the CLI fallback
// for one image's history. ref must already be validated.
func imageHistoryCommands(ref string) (string, string) {
	return "/v4.0.0/libpod/images/" + ref + "/history", "podman image history " + ref + " --format json"
}

// ListImageHistory reads the layer history of one image from the rootful store
// via the Libpod socket endpoint, falling back to the `podman image history`
// CLI. The reference is validated before it enters a command.
func (m *Manager) ListImageHistory(ref string) ([]types.PodmanImageLayer, error) {
	validated, err := validateImageRef(ref)
	if err != nil {
		return nil, err
	}
	endpoint, cli := imageHistoryCommands(validated)
	out, err := m.sshMgr.RunCommand(m.cfg, RootSocketOrCLICommand(endpoint, cli))
	if err != nil {
		return nil, err
	}
	return parseImageHistoryJSON(out)
}

// ListImageHistoryFor reads the layer history of an image from its own store:
// the rootful store for root images and the owning user store for rootless ones.
func (m *Manager) ListImageHistoryFor(img types.PodmanImage) ([]types.PodmanImageLayer, error) {
	if img.Rootless || img.UID != 0 || (img.User != "" && img.User != "root") {
		return m.listUserImageHistory(img.User, img.UID, img.ID)
	}
	return m.ListImageHistory(img.ID)
}

// listUserImageHistory reads one image's history from an unprivileged user's
// rootless store, with the same su and XDG_RUNTIME_DIR fallbacks listUserImages
// uses.
func (m *Manager) listUserImageHistory(user string, uid int, ref string) ([]types.PodmanImageLayer, error) {
	if err := validatePodmanUser(user, uid); err != nil {
		return nil, err
	}
	validated, err := validateImageRef(ref)
	if err != nil {
		return nil, err
	}
	endpoint, cli := imageHistoryCommands(validated)
	out, err := m.sshMgr.RunCommand(m.cfg, UserSocketOrCLICommand(user, uid, endpoint, cli))
	if err != nil {
		suCmd := fmt.Sprintf("su - %s -s /bin/sh -c \"XDG_RUNTIME_DIR=/run/user/%d %s\"", user, uid, cli)
		out, err = m.sshMgr.RunCommand(m.cfg, suCmd)
		if err != nil {
			directCmd := fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d %s", uid, cli)
			out, err = m.sshMgr.RunCommand(m.cfg, directCmd)
			if err != nil {
				return nil, err
			}
		}
	}
	return parseImageHistoryJSON(out)
}

// ListAllContainers returns all containers across both root and unprivileged users
func (m *Manager) ListAllContainers() ([]types.PodmanContainer, error) {
	var all []types.PodmanContainer

	rootCmd := RootSocketOrCLICommand("/v4.0.0/libpod/containers/json?all=true", "podman ps --all --format json")
	out, err := m.sshMgr.RunCommand(m.cfg, rootCmd)
	if err == nil {
		if rootContainers, parseErr := parseContainersJSON(out, "root", 0); parseErr == nil {
			if rootStats, sErr := m.CollectStats("root", 0); sErr == nil && len(rootStats) > 0 {
				EnrichContainersWithStats(rootContainers, rootStats)
			}
			all = append(all, rootContainers...)
		}
	}

	unprivUsers, probeErr := m.ProbeUnprivilegedUsers()
	if probeErr != nil && err != nil {
		return nil, fmt.Errorf("failed to list root and rootless containers: %w", err)
	}
	for _, u := range unprivUsers {
		all = append(all, u.Containers...)
	}

	return all, nil
}

// ListImages lists images from the rootful Podman image store via the Libpod
// `/v4.0.0/libpod/images/json` socket endpoint, falling back to the
// `podman images --format json` CLI.
func (m *Manager) ListImages() ([]types.PodmanImage, error) {
	cmd := RootSocketOrCLICommand("/v4.0.0/libpod/images/json", "podman images --format json")
	out, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err != nil {
		return nil, err
	}
	return parseImagesJSON(out, "root", 0)
}

// ListAllImages returns images across the rootful store and every
// unprivileged user store discovered by ProbeUnprivilegedUsers. A failing
// user store is skipped; an error is returned only when the root store failed
// and no image was parsed at all.
func (m *Manager) ListAllImages() ([]types.PodmanImage, error) {
	var all []types.PodmanImage

	rootImages, rootErr := m.ListImages()
	if rootErr == nil {
		all = append(all, rootImages...)
	}

	unprivUsers, _ := m.ProbeUnprivilegedUsers()
	for _, u := range unprivUsers {
		userImages, err := m.listUserImages(u.User, u.UID)
		if err != nil {
			continue
		}
		all = append(all, userImages...)
	}

	if rootErr != nil && len(all) == 0 {
		return nil, fmt.Errorf("failed to list root and rootless images: %w", rootErr)
	}
	return all, nil
}

// ListPods queries podman pods via rootful/rootless Libpod sockets first, falling back to podman pod ps --format json
// and synthesizing pod membership from container Pod/PodName fields when pods/json is empty.
func (m *Manager) ListPods() ([]types.PodmanPod, error) {
	var pods []types.PodmanPod

	cmd := RootSocketOrCLICommand("/v4.0.0/libpod/pods/json", "podman pod ps --format json")
	out, rootErr := m.sshMgr.RunCommand(m.cfg, cmd)

	rootContainersCmd := RootSocketOrCLICommand("/v4.0.0/libpod/containers/json?all=true", "podman ps --all --format json")
	rootContainersOut, rcErr := m.sshMgr.RunCommand(m.cfg, rootContainersCmd)
	var rootContainers []types.PodmanContainer
	if rcErr == nil {
		rootContainers, _ = parseContainersJSON(rootContainersOut, "root", 0)
		if rootStats, sErr := m.CollectStats("root", 0); sErr == nil && len(rootStats) > 0 {
			EnrichContainersWithStats(rootContainers, rootStats)
		}
	}

	var rootPods []types.PodmanPod
	if rootErr == nil {
		var rawPods []struct {
			ID     string `json:"Id"`
			IdAlt  string `json:"ID"`
			IdAlt2 string `json:"id"`
			Name   string `json:"Name"`
			Status string `json:"Status"`
		}
		if parseErr := json.Unmarshal([]byte(strings.TrimSpace(out)), &rawPods); parseErr != nil && strings.TrimSpace(out) != "" {
			rootErr = fmt.Errorf("failed to parse pods json: %w", parseErr)
		} else {
			for _, rp := range rawPods {
				pid := rp.ID
				if pid == "" {
					pid = rp.IdAlt
				}
				if pid == "" {
					pid = rp.IdAlt2
				}
				rootPods = append(rootPods, types.PodmanPod{
					ID:       pid,
					Name:     rp.Name,
					Status:   rp.Status,
					User:     "root",
					UID:      0,
					Rootless: false,
				})
			}
		}
	}

	mergedRootPods := groupAndSynthesizePods(rootContainers, rootPods, "root", 0)
	if len(mergedRootPods) > 0 {
		pods = append(pods, mergedRootPods...)
		rootErr = nil
	}

	// Probe unprivileged users for rootless pods and containers
	unprivUsers, probeErr := m.ProbeUnprivilegedUsers()
	if probeErr == nil {
		for _, u := range unprivUsers {
			pods = append(pods, u.Pods...)
		}
	}

	if rootErr != nil && len(pods) == 0 {
		return nil, fmt.Errorf("failed to list pods: %w", rootErr)
	}

	return pods, nil
}

// RestartPod restarts a pod (querying rootful socket/CLI first, then searching unprivileged users if not found in root)
func (m *Manager) RestartPod(podName string) error {
	if err := validatePodmanName(podName); err != nil {
		return err
	}
	sockURL := fmt.Sprintf("http://d/v4.0.0/libpod/pods/%s/restart", podName)
	cmd := fmt.Sprintf(
		"run0 --background=no curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"sudo -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"doas -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"run0 --background=no podman pod restart %s 2>/dev/null || "+
			"sudo -n podman pod restart %s 2>/dev/null || "+
			"doas -n podman pod restart %s 2>/dev/null || "+
			"podman pod restart %s",
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		podName, podName, podName, podName,
	)
	_, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err == nil {
		return nil
	}

	if unprivUsers, probeErr := m.ProbeUnprivilegedUsers(); probeErr == nil {
		for _, u := range unprivUsers {
			for _, p := range u.Pods {
				if p.Name == podName || p.ID == podName {
					if userErr := validatePodmanUser(u.User, u.UID); userErr != nil {
						return userErr
					}
					uSock := RootlessSocketPath(u.UID)
					userCmd := fmt.Sprintf(
						"run0 --background=no curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"sudo -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"doas -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"run0 --background=no --user %s curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"run0 --background=no --user %s podman pod restart %s 2>/dev/null || "+
							"sudo -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman pod restart %s 2>/dev/null || "+
							"doas -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman pod restart %s 2>/dev/null || "+
							"XDG_RUNTIME_DIR=/run/user/%d podman pod restart %s",
						uSock, sockURL,
						uSock, sockURL,
						uSock, sockURL,
						u.User, uSock, sockURL,
						uSock, sockURL,
						u.User, podName,
						u.User, u.UID, podName,
						u.User, u.UID, podName,
						u.UID, podName,
					)
					_, userErr := m.sshMgr.RunCommand(m.cfg, userCmd)
					return userErr
				}
			}
		}
	}
	return err
}

// ContainerAction performs start, stop, restart, or inspect via Podman socket first (escalating with run0 -> sudo -n -> doas -n -> none), falling back to CLI and unprivileged users if needed.
func (m *Manager) ContainerAction(containerName, action string) error {
	if err := validatePodmanName(containerName); err != nil {
		return err
	}
	if err := validatePodmanAction(action); err != nil {
		return err
	}
	sockURL := fmt.Sprintf("http://d/v4.0.0/libpod/containers/%s/%s", containerName, action)
	cmd := fmt.Sprintf(
		"run0 --background=no curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"sudo -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"doas -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
			"run0 --background=no podman %s %s 2>/dev/null || "+
			"sudo -n podman %s %s 2>/dev/null || "+
			"doas -n podman %s %s 2>/dev/null || "+
			"podman %s %s",
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		RootSocketPath, sockURL,
		action, containerName,
		action, containerName,
		action, containerName,
		action, containerName,
	)
	_, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err == nil {
		return nil
	}

	if unprivUsers, probeErr := m.ProbeUnprivilegedUsers(); probeErr == nil {
		for _, u := range unprivUsers {
			for _, c := range u.Containers {
				if c.Name == containerName || c.ID == containerName {
					if userErr := validatePodmanUser(u.User, u.UID); userErr != nil {
						return userErr
					}
					uSock := RootlessSocketPath(u.UID)
					userCmd := fmt.Sprintf(
						"run0 --background=no curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"sudo -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"doas -n curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"run0 --background=no --user %s curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"curl -s -f -X POST --unix-socket %s %q 2>/dev/null || "+
							"run0 --background=no --user %s podman %s %s 2>/dev/null || "+
							"sudo -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman %s %s 2>/dev/null || "+
							"doas -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman %s %s 2>/dev/null || "+
							"XDG_RUNTIME_DIR=/run/user/%d podman %s %s",
						uSock, sockURL,
						uSock, sockURL,
						uSock, sockURL,
						u.User, uSock, sockURL,
						uSock, sockURL,
						u.User, action, containerName,
						u.User, u.UID, action, containerName,
						u.User, u.UID, action, containerName,
						u.UID, action, containerName,
					)
					_, userErr := m.sshMgr.RunCommand(m.cfg, userCmd)
					return userErr
				}
			}
		}
	}
	return err
}

// GetContainerLogs returns recent logs (falling back to unprivileged user if needed)
func (m *Manager) GetContainerLogs(containerName string, tail int) (string, error) {
	if err := validatePodmanName(containerName); err != nil {
		return "", err
	}
	if tail < 0 {
		return "", fmt.Errorf("invalid log tail %d", tail)
	}
	cmd := fmt.Sprintf(
		"run0 --background=no podman logs --tail %d %s 2>&1 || "+
			"sudo -n podman logs --tail %d %s 2>&1 || "+
			"doas -n podman logs --tail %d %s 2>&1 || "+
			"podman logs --tail %d %s",
		tail, containerName, tail, containerName, tail, containerName, tail, containerName,
	)
	out, err := m.sshMgr.RunCommand(m.cfg, cmd)
	if err == nil {
		return out, nil
	}

	if unprivUsers, probeErr := m.ProbeUnprivilegedUsers(); probeErr == nil {
		for _, u := range unprivUsers {
			for _, c := range u.Containers {
				if c.Name == containerName || c.ID == containerName {
					if userErr := validatePodmanUser(u.User, u.UID); userErr != nil {
						return "", userErr
					}
					userCmd := fmt.Sprintf(
						"run0 --background=no --user %s podman logs --tail %d %s 2>&1 || "+
							"sudo -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman logs --tail %d %s 2>&1 || "+
							"doas -n -u %s XDG_RUNTIME_DIR=/run/user/%d podman logs --tail %d %s 2>&1 || "+
							"XDG_RUNTIME_DIR=/run/user/%d podman logs --tail %d %s",
						u.User, tail, containerName,
						u.User, u.UID, tail, containerName,
						u.User, u.UID, tail, containerName,
						u.UID, tail, containerName,
					)
					return m.sshMgr.RunCommand(m.cfg, userCmd)
				}
			}
		}
	}
	return out, err
}
