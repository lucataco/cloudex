package node

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Runtime runs machines under Docker (v0.2.2 M4): one container and one
// network for each sandbox, built by MachineSpec and NetFor, on the node's
// machine pool. It makes, starts, stops and removes them when the deployment
// asks (ops create, start, stop and delete), and reports what Docker says
// happened to them (state messages). Machines carry no restart policy: after
// the host reboots they stay stopped, with their disks, until they're
// started again.
type Runtime struct {
	Docker *Docker
	NodeID string
	Pool   netip.Prefix
	// Self is the agent's own container, which joins each machine network at
	// .2; empty when the agent doesn't run in one (it then can't run machines).
	Self string
	// Allowed are the image repositories machines may run; ImageOverride, when
	// set, is used instead of the deployment's image (it must be allowed too).
	Allowed       []string
	ImageOverride string
	// DockerRoot is where Docker's data root is mounted, read-only, for its
	// free space; empty when it isn't.
	DockerRoot string
	Unisolated bool
	// HostProbes are the host's own addresses and its LAN's (ip:port), which the
	// installer found and the self-test must find closed.
	HostProbes []string
	Log        *log.Logger
	// KeepFreeGB is the floor for Docker's free space (guard.go); DiskGB caps
	// each machine's writable layer where the storage driver can.
	KeepFreeGB float64
	DiskGB     int
	// Direct is the direct port (v0.2.3), which the self-test probes; nil
	// when it's off.
	Direct *Direct
	// Forks is forks.json (fork.go): the fork points this node committed.
	Forks *ForkBook
	// FreeSpace, in tests, stands in for the free space under DockerRoot.
	FreeSpace func() float64
	// Subnet hands out machine networks round-robin over the pool, so a
	// deleted machine's /28 isn't reused at once (review H8): LastSubnet is
	// the last one given, kept across restarts with SaveSubnet.
	LastSubnet func() netip.Prefix
	SaveSubnet func(netip.Prefix)

	// Called when the facts change, and when a machine starts or stops.
	OnFacts func()
	// Called when a pull of the machine image finishes, if a caller was told
	// meanwhile that it was still coming. The agent runs the self-test then:
	// the one at start was that caller, and its next try is up to a minute
	// away.
	OnPulled func()
	OnState  func(Machine)

	mu      sync.Mutex // lifecycle and allocation
	factsMu sync.Mutex
	image   string // the image machines run
	img     ImageFact
	pulling bool
	// turnedAway: a caller was told the image is still coming, during this pull.
	turnedAway   bool
	iso          Isolation
	report       *SelfTestReport
	testingSince time.Time
	dinfo        *DockerInfo
	infoAt     time.Time
	notes      map[string]string // why the agent stopped a machine itself, until Docker says it stopped
	noQuota    bool              // the storage driver refused StorageOpt
	forkMu     sync.Mutex
	commits    map[string]*commitRun // fork points being committed
	// reserved is the disk each commit under way expects to take (bytes),
	// which the next commit's free-space check counts as taken (review F-M1).
	reserved map[string]int64
}

// MinFreeGB is the least free space on Docker's disk a new machine needs
// (more when the node's floor is higher: guard.go).
const MinFreeGB = 10.0

// VerdictMaxAge is how long a self-test's verdict counts without a new one:
// self-tests that keep failing to run (an error, not a verdict) mustn't leave
// an old pass standing for ever (review H3).
var VerdictMaxAge = 2*SelfTestEvery + 10*time.Minute

// DefaultImageRepo is the only image repository allowed unless the installer widens the list.
const DefaultImageRepo = "ghcr.io/lucataco/cloudex-base"

var imageRef = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*(:[0-9]{1,5})?/)?[a-z0-9][a-z0-9._/-]{0,200}(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// ImageRepo is an image reference without its tag and digest.
func ImageRepo(ref string) string {
	repo, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo
}

// ImageAllowed says whether machines may run ref.
func ImageAllowed(ref string, allowed []string) error {
	if !imageRef.MatchString(ref) {
		return fmt.Errorf("%q isn't an image reference", ref)
	}
	if len(allowed) == 0 {
		allowed = []string{DefaultImageRepo}
	}
	repo := ImageRepo(ref)
	for _, a := range allowed {
		if repo == a {
			return nil
		}
	}
	return fmt.Errorf("machines on this node may run only %s, not %s (the installer's --allow-image widens the list)", strings.Join(allowed, ", "), repo)
}

func (r *Runtime) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log.Printf(format, args...)
	}
}

func (r *Runtime) changed() {
	if r.OnFacts != nil {
		r.OnFacts()
	}
}

// ---------------------------------------------------------------- facts

// DockerFacts are what Docker says about the host.
func (r *Runtime) dockerInfo(ctx context.Context) (*DockerInfo, error) {
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	if r.dinfo != nil && time.Since(r.infoAt) < time.Minute {
		return r.dinfo, nil
	}
	i, err := r.Docker.Info(ctx)
	if err != nil {
		return r.dinfo, err
	}
	r.dinfo, r.infoAt = i, time.Now()
	return i, nil
}

// Sysbox says whether Docker lists sysbox-runc.
func (r *Runtime) Sysbox(ctx context.Context) bool {
	i, err := r.dockerInfo(ctx)
	if err != nil || i == nil {
		return false
	}
	_, ok := i.Runtimes["sysbox-runc"]
	return ok
}

// FreeGB is the free space on Docker's disk; -1 when it can't tell.
func (r *Runtime) FreeGB() float64 {
	if r.FreeSpace != nil {
		return r.FreeSpace()
	}
	if r.DockerRoot == "" {
		return -1
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(r.DockerRoot, &st); err != nil {
		return -1
	}
	return float64(st.Bavail) * float64(st.Bsize) / 1e9
}

// Facts adds Docker's view, the disk, the self-test and the image to f.
func (r *Runtime) Facts(f Facts) Facts {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if i, err := r.dockerInfo(ctx); err == nil && i != nil {
		if i.NCPU > 0 {
			n := i.NCPU
			f.CPUs = &n
		}
		if i.MemTotal > 0 {
			mb := int(i.MemTotal >> 20)
			f.MemoryMB = &mb
		}
		if _, ok := i.Runtimes["sysbox-runc"]; ok {
			f.Runtime = "sysbox"
		}
	}
	if gb := r.FreeGB(); gb >= 0 {
		gb = float64(int(gb*10)) / 10
		f.DiskFreeGB = &gb
	}
	if i, err := r.dockerInfo(ctx); err == nil && i != nil {
		f.Forks = r.forkFact(ctx, i)
	}
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	iso := r.iso
	if iso.Firewall == "" {
		iso.Firewall = "unchecked"
	}
	iso.Unisolated = r.Unisolated
	f.Isolation = iso
	if r.img.Ref != "" {
		img := r.img
		f.Image = &img
	}
	return f
}

// ---------------------------------------------------------------- the image

// SetImage is the image the deployment says machines run (its welcome
// message), unless the installer gave one. It's pulled at once.
func (r *Runtime) SetImage(ref string) {
	if r.ImageOverride != "" {
		ref = r.ImageOverride
	}
	r.factsMu.Lock()
	same := r.image == ref
	r.image = ref
	if !same {
		r.img = ImageFact{Ref: ref, State: "missing"}
	}
	r.factsMu.Unlock()
	if err := ImageAllowed(ref, r.Allowed); err != nil {
		r.factsMu.Lock()
		r.img = ImageFact{Ref: ref, State: "refused"}
		r.factsMu.Unlock()
		r.logf("the deployment's image is refused: %v", err)
		r.changed()
		return
	}
	go r.EnsureImage(context.Background())
}

// Image is the image machines run now.
func (r *Runtime) Image() string {
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	if r.ImageOverride != "" {
		return r.ImageOverride
	}
	return r.image
}

// EnsureImage pulls the image when Docker doesn't have it, once at a time.
func (r *Runtime) EnsureImage(ctx context.Context) error {
	ref := r.Image()
	if ref == "" {
		return errors.New("the deployment hasn't said which image machines run yet")
	}
	if err := ImageAllowed(ref, r.Allowed); err != nil {
		return err
	}
	have, err := r.Docker.HasImage(ctx, ref)
	if err != nil {
		return err
	}
	set := func(state string, p *float64) {
		r.factsMu.Lock()
		if r.image == ref || r.ImageOverride == ref {
			r.img = ImageFact{Ref: ref, State: state, Progress: p}
		}
		r.factsMu.Unlock()
	}
	if have {
		set("present", nil)
		r.changed()
		return nil
	}
	r.factsMu.Lock()
	if r.pulling {
		r.turnedAway = true
		r.factsMu.Unlock()
		return fmt.Errorf("pulling %s; try again when node info says it's present", ref)
	}
	r.pulling, r.turnedAway = true, false
	r.factsMu.Unlock()
	turnedAway := false
	defer func() {
		r.factsMu.Lock()
		r.pulling, turnedAway = false, r.turnedAway
		r.factsMu.Unlock()
		if err == nil && turnedAway && r.OnPulled != nil {
			r.OnPulled()
		}
	}()
	r.logf("pulling %s", ref)
	t0, last := time.Now(), time.Time{}
	zero := 0.0
	set("pulling", &zero)
	r.changed()
	err = r.Docker.Pull(ctx, ref, func(p float64) {
		p = float64(int(p*1000)) / 1000
		set("pulling", &p)
		if time.Since(last) > 5*time.Second {
			last = time.Now()
			r.changed()
		}
	})
	if err != nil {
		set("missing", nil)
		r.changed()
		return err
	}
	r.logf("pulled %s in %v", ref, time.Since(t0).Round(100*time.Millisecond))
	set("present", nil)
	r.changed()
	return nil
}

// ---------------------------------------------------------------- machines

// MachineInfo is a machine's answer to create and start.
type MachineInfo struct {
	Address   string `json:"address"`
	Container string `json:"container"`
	State     string `json:"state"`
	// Created is set when create made the machine, not when it was there
	// already, so the Worker can tell a sandbox whose machine was removed
	// outside Cloudex that it started over.
	Created bool `json:"created,omitempty"`
	// CA is the node CA's certificate (M6), in start's answer, which the
	// machine trusts for the provider hosts; empty before the deployment has
	// named them.
	CA string `json:"ca,omitempty"`
}

func (r *Runtime) labels(extra ...string) []string {
	return append([]string{LabelNode + "=" + r.NodeID}, extra...)
}

// container finds a sandbox's machine.
func (r *Runtime) container(ctx context.Context, sandbox string) (*ContainerDetail, error) {
	cs, err := r.Docker.Containers(ctx, r.labels(LabelSandbox+"="+sandbox, LabelRole+"=machine")...)
	if err != nil {
		return nil, err
	}
	if len(cs) == 0 {
		return nil, nil
	}
	return r.Docker.ContainerInspect(ctx, cs[0].ID)
}

// VerdictWait is how long create and start wait for the agent's first
// self-test when none is actively running yet (for example, while startup
// sweep is still running). VerdictMaxWait caps waiting while a self-test is
// actively in flight so a slow host finishes its test after an agent restart
// instead of refusing machines mid-test.
var (
	VerdictWait    = 60 * time.Second
	VerdictMaxWait = 3 * time.Minute
)

// awaitVerdict waits until the self-test has a verdict, up to VerdictWait when
// idle or VerdictMaxWait while a self-test is actively running.
func (r *Runtime) awaitVerdict(ctx context.Context) {
	now := time.Now()
	idleDeadline := now.Add(VerdictWait)
	maxDeadline := now.Add(VerdictMaxWait)
	for {
		r.factsMu.Lock()
		checked := r.Unisolated || r.iso.Firewall == "pass" || r.iso.Firewall == "fail"
		running := !r.testingSince.IsZero()
		r.factsMu.Unlock()
		if checked {
			return
		}
		now = time.Now()
		if !now.Before(maxDeadline) || (!running && !now.Before(idleDeadline)) {
			return
		}
		if sleepCtx(ctx, 250*time.Millisecond) != nil {
			return
		}
	}
}

// isolated refuses machines while the self-test doesn't pass, unless the
// node joined with --unisolated (for testing only).
func (r *Runtime) isolated() error {
	if r.Unisolated {
		return nil
	}
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	switch r.iso.Firewall {
	case "pass":
		if age := time.Since(time.UnixMilli(r.iso.CheckedAt)); r.iso.CheckedAt > 0 && age > VerdictMaxAge {
			return fmt.Errorf("this node's last isolation self-test passed %v ago, and none has run since (%s); it runs no new machines until one passes", age.Round(time.Minute), strings.Join(r.iso.Failed, "; "))
		}
		return nil
	case "fail":
		return fmt.Errorf("this node's isolation self-test fails (%s), so it runs no machines; check its firewall (cloudex-node-firewall.service), or join with --unisolated, for testing only", strings.Join(r.iso.Failed, "; "))
	default:
		if !r.testingSince.IsZero() {
			return fmt.Errorf("this node's isolation self-test is still running (started %s ago); try again in a minute", time.Since(r.testingSince).Round(time.Second))
		}
		return errors.New("this node hasn't finished its isolation self-test yet; try again in a minute")
	}
}

func (r *Runtime) ready() error {
	if r.Self == "" {
		return errors.New("this agent doesn't run in its container (cloudex-node), so it can't run machines")
	}
	if r.NodeID == "" {
		return errors.New("this node hasn't joined")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if i, err := r.dockerInfo(ctx); err == nil && i != nil {
		if err := DockerTooOld(i.ServerVersion); err != nil {
			return err
		}
	}
	return nil
}

// Create makes a sandbox's machine and its network, without starting it.
// Asking again for one that exists answers with it.
func (r *Runtime) Create(ctx context.Context, req MachineRequest) (*MachineInfo, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	if !sandboxID.MatchString(req.Sandbox) {
		return nil, errors.New("not a sandbox id")
	}
	r.awaitVerdict(ctx)
	if err := r.isolated(); err != nil {
		return nil, err
	}
	image := r.Image()
	// A fork's image (fork.go) is this node's own, checked against its
	// record, not the allowed list; --machine-image doesn't replace it.
	fork := IsForkRef(req.Image)
	if !fork {
		if req.Image != "" && r.ImageOverride == "" {
			image = req.Image
		}
		if err := ImageAllowed(image, r.Allowed); err != nil {
			return nil, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, err := r.container(ctx, req.Sandbox); err != nil {
		return nil, err
	} else if c != nil {
		return r.describe(c, req.Sandbox), nil
	}
	if fork {
		id, err := r.forkImage(ctx, req.Image)
		if err != nil {
			return nil, err
		}
		image = id
	}
	if err := r.roomForMachine(); err != nil {
		return nil, err
	}
	if have, err := r.Docker.HasImage(ctx, image); err != nil {
		return nil, err
	} else if !have {
		if image == r.Image() {
			go r.EnsureImage(context.Background())
		}
		return nil, fmt.Errorf("the node is still pulling %s; try again when node info says it's present", image)
	}
	info, _ := r.dockerInfo(ctx)
	h := MachineHost{NodeID: r.NodeID, Image: image, Sysbox: r.Sysbox(ctx)}
	if info != nil {
		h.HostCPU, h.HostMB = info.NCPU, int(info.MemTotal>>20)
		h.DiskGB = r.diskCap(info)
	}
	n, err := r.newNetwork(ctx, req.Sandbox, "machine")
	if err != nil {
		return nil, err
	}
	h.Network = n
	body, err := MachineSpec(req, h)
	if err == nil {
		_, err = r.Docker.ContainerCreate(ctx, n.Name, body)
		var de *DockerError
		if h.DiskGB > 0 && errors.As(err, &de) && (strings.Contains(de.Message, "storage-opt") || strings.Contains(de.Message, "quota") || strings.Contains(de.Message, "storage option")) {
			// The driver can't cap it after all (overlay2 on xfs without pquota):
			// the disk watchdog is the limit.
			r.logf("Docker can't cap a machine's disk here (%s); the disk watchdog is the limit", de.Message)
			r.factsMu.Lock()
			r.noQuota = true
			r.factsMu.Unlock()
			body.HostConfig.StorageOpt = nil
			_, err = r.Docker.ContainerCreate(ctx, n.Name, body)
		}
	}
	if err != nil {
		r.removeNetwork(context.Background(), n)
		return nil, err
	}
	r.logf("%s: made its machine on %s (%s)", req.Sandbox, n.Subnet, n.Bridge)
	if fork {
		r.forkMade(req.Image, req.Sandbox)
	}
	return &MachineInfo{Address: n.Machine.String(), Container: n.Name, State: "stopped", Created: true}, nil
}

// roomForMachine says whether Docker's disk leaves the floor for a new
// machine, counting what the fork copies under way will take (2026-11-14
// re-review 7: a create during a commit could take the node under it).
func (r *Runtime) roomForMachine() error {
	gb := r.FreeGB()
	if gb < 0 {
		return nil
	}
	if gb < r.minFree() {
		return fmt.Errorf("Docker's disk on this node has %.1f GB free; new machines need %.0f", gb, r.minFree())
	}
	if res := r.reservedGB(); gb-res < r.minFree() {
		return fmt.Errorf("Docker's disk on this node has %.1f GB free, but a fork being copied now will take about %.1f GB of it; new machines need %.0f. Try again when the copy finishes", gb, res, r.minFree())
	}
	return nil
}

func (r *Runtime) describe(c *ContainerDetail, sandbox string) *MachineInfo {
	addr := ""
	for name, n := range c.NetworkSettings.Networks {
		if name == "cloudex-"+sandbox || addr == "" {
			addr = n.IPAddress
		}
	}
	state := "stopped"
	if c.State.Running {
		state = "running"
	}
	return &MachineInfo{Address: addr, Container: strings.TrimPrefix(c.Name, "/"), State: state}
}

// diskCap is the size cap for a new machine's writable layer, where the
// storage driver has quotas: btrfs, zfs, and overlay2 on xfs (which also
// needs the pquota mount option; Docker says so at create, and then the cap
// is dropped). Not overlayfs on ext4, the usual case, nor the containerd
// image store: there the disk watchdog is the limit.
func (r *Runtime) diskCap(info *DockerInfo) int {
	r.factsMu.Lock()
	no := r.noQuota
	r.factsMu.Unlock()
	if r.DiskGB <= 0 || no {
		return 0
	}
	switch {
	case info.Driver == "btrfs" || info.Driver == "zfs":
		return r.DiskGB
	case info.Driver == "overlay2" && info.BackingFS() == "xfs":
		return r.DiskGB
	}
	return 0
}

// newNetwork makes a network for a sandbox (or a probe) on the next free
// /28, and attaches the agent at .2.
func (r *Runtime) newNetwork(ctx context.Context, id, role string) (MachineNet, error) {
	all, err := r.Docker.Networks(ctx)
	if err != nil {
		return MachineNet{}, err
	}
	var used []netip.Prefix
	for _, nw := range all {
		for _, c := range nw.IPAM.Config {
			if p, err := netip.ParsePrefix(c.Subnet); err == nil {
				used = append(used, p)
			}
		}
	}
	last := netip.Prefix{}
	if r.LastSubnet != nil {
		last = r.LastSubnet()
	}
	for tries := 0; tries < 4; tries++ {
		sub, err := NextSubnetAfter(r.Pool, used, last)
		if err != nil {
			return MachineNet{}, err
		}
		n, err := NetFor(id, sub)
		if err != nil {
			return MachineNet{}, err
		}
		_, err = r.Docker.NetworkCreate(ctx, NetworkCreate{
			Name:   n.Name,
			Driver: "bridge",
			IPAM:   IPAM{Driver: "default", Config: []IPAMConfig{{Subnet: n.Subnet.String(), Gateway: n.Gateway.String()}}},
			Options: map[string]string{
				"com.docker.network.bridge.name":                 n.Bridge,
				"com.docker.network.bridge.enable_icc":           "true", // the machine and the agent
				"com.docker.network.bridge.enable_ip_masquerade": "true",
			},
			Labels: map[string]string{LabelNode: r.NodeID, LabelSandbox: id, LabelRole: role},
		})
		var de *DockerError
		if errors.As(err, &de) && (strings.Contains(de.Message, "overlap") || de.Status == 409) {
			used = append(used, sub) // taken meanwhile, or by something that isn't a network
			continue
		}
		if err != nil {
			return MachineNet{}, err
		}
		if r.SaveSubnet != nil {
			r.SaveSubnet(sub)
		}
		if err := r.Docker.NetworkConnect(ctx, n.Name, r.Self, n.Agent.String(), -1000); err != nil {
			r.Docker.NetworkRemove(context.Background(), n.Name)
			return MachineNet{}, fmt.Errorf("attaching the agent to %s: %w", n.Name, err)
		}
		return n, nil
	}
	return MachineNet{}, errors.New("couldn't find a free network for the machine")
}

func (r *Runtime) removeNetwork(ctx context.Context, n MachineNet) {
	if r.Self != "" {
		r.Docker.NetworkDisconnect(ctx, n.Name, r.Self)
	}
	if err := r.Docker.NetworkRemove(ctx, n.Name); err != nil {
		r.logf("removing the network %s: %v", n.Name, err)
	}
}

// ReadyCheck exits 0 once the entrypoint is ready in this start of the
// machine, and 3 while it holds for a restore, as sandbox.ts's BOOT_CHECK.
const ReadyCheck = `b=$(cat /run/cloudex-boot 2>/dev/null) || b=$(cat /proc/sys/kernel/random/boot_id); ` +
	`[ "$(cat /run/cloudex-ready 2>/dev/null)" = "$b" ] && exit 0; [ "$(cat /run/cloudex-held 2>/dev/null)" = "$b" ] && exit 3; exit 1`

// Start starts a sandbox's machine and waits until its entrypoint is ready,
// or, with hold, holds for a restore (a machine made with hold to start from
// a named save). A machine made with hold that starts again without it, a
// resume, carries CLOUDEX_HOLD=1 for life (Docker keeps a container's
// environment), so it's let go at once.
func (r *Runtime) Start(ctx context.Context, sandbox string, hold bool) (*MachineInfo, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	r.awaitVerdict(ctx)
	if err := r.isolated(); err != nil {
		return nil, err
	}
	if gb := r.FreeGB(); gb >= 0 && gb < r.keepFree() {
		return nil, fmt.Errorf("Docker's disk on this node has %.1f GB free, under its floor of %.0f GB, so machines don't start: free space on the host first", gb, r.keepFree())
	}
	r.mu.Lock()
	c, err := r.container(ctx, sandbox)
	if err == nil && c == nil {
		err = fmt.Errorf("no machine here runs %s", sandbox)
	}
	if err == nil {
		// After a reboot the agent's address on the network is kept, but check.
		if err = r.attachSelf(ctx, sandbox); err == nil {
			err = r.Docker.ContainerStart(ctx, c.ID)
		}
	}
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	t0 := time.Now()
	if !hold && slices.Contains(c.Config.Env, "CLOUDEX_HOLD=1") {
		// /run is a tmpfs, so the entrypoint's hold finds this at once.
		if _, code, err := r.Docker.Run(ctx, c.ID, "0", []string{"/bin/sh", "-c", ": > /run/cloudex-go"}); err != nil || code != 0 {
			r.logf("%s: letting a held machine go: exit %d %v", sandbox, code, err)
		}
	}
	if err := r.waitReady(ctx, c.ID, 90*time.Second); err != nil {
		return nil, err
	}
	r.logf("%s: started, ready in %v", sandbox, time.Since(t0).Round(time.Millisecond))
	c, err = r.Docker.ContainerInspect(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	return r.describe(c, sandbox), nil
}

// Reattach puts the agent back on each machine network it isn't on, at its
// .2. When the installer runs again (an upgrade, or new direct addresses), it
// replaces the agent's container and leaves the machines running; the new
// container starts on cloudex-node alone, so until now a running machine
// lost exec, ssh and cloudex.internal until it was stopped and started
// (v0.2.3 M4, on cataco). The egress loop calls it every 30 s.
func (r *Runtime) Reattach(ctx context.Context, nets map[string]MachineNet) {
	if r.Self == "" || len(nets) == 0 {
		return
	}
	self, err := r.Docker.ContainerInspect(ctx, r.Self)
	if err != nil {
		return
	}
	for id, n := range nets {
		if _, ok := self.NetworkSettings.Networks[n.Name]; ok {
			continue
		}
		// Under the lifecycle lock, and looked at again: a create or a delete
		// may have attached or removed it meanwhile (a delete disconnects the
		// agent before it removes the network, under this lock).
		r.mu.Lock()
		now, err := r.Docker.ContainerInspect(ctx, r.Self)
		if err == nil {
			if _, ok := now.NetworkSettings.Networks[n.Name]; ok {
				r.mu.Unlock()
				continue
			}
			err = r.Docker.NetworkConnect(ctx, n.Name, r.Self, n.Agent.String(), -1000)
		}
		r.mu.Unlock()
		if IsNotFound(err) {
			continue // deleted meanwhile
		} else if err != nil {
			r.logf("%s: joining its network again: %v", id, err)
		} else {
			r.logf("%s: joined its network again at %s (the agent's container was replaced)", id, n.Agent)
		}
	}
}

// attachSelf makes sure the agent is on the sandbox's network at .2.
func (r *Runtime) attachSelf(ctx context.Context, sandbox string) error {
	self, err := r.Docker.ContainerInspect(ctx, r.Self)
	if err != nil {
		return fmt.Errorf("the agent's own container: %w", err)
	}
	name := "cloudex-" + sandbox
	if _, ok := self.NetworkSettings.Networks[name]; ok {
		return nil
	}
	ns, err := r.Docker.Networks(ctx, r.labels(LabelSandbox+"="+sandbox)...)
	if err != nil || len(ns) == 0 || len(ns[0].IPAM.Config) == 0 {
		return fmt.Errorf("the machine's network is missing: %v", err)
	}
	sub, err := netip.ParsePrefix(ns[0].IPAM.Config[0].Subnet)
	if err != nil {
		return err
	}
	n, err := NetFor(sandbox, sub)
	if err != nil {
		return err
	}
	return r.Docker.NetworkConnect(ctx, n.Name, r.Self, n.Agent.String(), -1000)
}

func (r *Runtime) waitReady(ctx context.Context, id string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, code, err := r.Docker.Run(cctx, id, "0", []string{"/bin/sh", "-c", ReadyCheck})
		cancel()
		if err == nil && (code == 0 || code == 3) {
			return nil
		}
		if errors.Is(err, ErrRunOutput) {
			// The check prints nothing, so its sh was replaced: asking again
			// would only leave more of its endless execs in Docker (review H1).
			return fmt.Errorf("the machine's ready check printed more than %d KiB, so its /bin/sh isn't the image's: the machine isn't usable", RunOutputMax>>10)
		}
		if c, ierr := r.Docker.ContainerInspect(ctx, id); ierr == nil && !c.State.Running {
			return fmt.Errorf("the machine exited while starting (exit %d)", c.State.ExitCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the machine wasn't ready within %v", limit)
		}
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

// Stop stops a sandbox's machine; its disk stays.
func (r *Runtime) Stop(ctx context.Context, sandbox string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err := r.container(ctx, sandbox)
	if err != nil {
		return err
	}
	if c == nil {
		return fmt.Errorf("no machine here runs %s", sandbox)
	}
	return r.Docker.ContainerStop(ctx, c.ID, StopSeconds)
}

// Delete removes a sandbox's machine, its anonymous volumes and its network.
//
// forkRef is the fork image the Worker placed it on, if any: a fork deleted
// before its machine was made counts as made, so that its point's image can
// go (review F-L1).
func (r *Runtime) Delete(ctx context.Context, sandbox string, forkRef ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cs, err := r.Docker.Containers(ctx, r.labels(LabelSandbox+"="+sandbox)...)
	if err != nil {
		return err
	}
	var images []string
	for _, c := range cs {
		if err := r.Docker.ContainerRemove(ctx, c.ID); err != nil {
			return err
		}
		if c.ImageID != "" {
			images = append(images, c.ImageID)
		}
	}
	ns, err := r.Docker.Networks(ctx, r.labels(LabelSandbox+"="+sandbox)...)
	if err != nil {
		return err
	}
	for _, n := range ns {
		if r.Self != "" {
			r.Docker.NetworkDisconnect(ctx, n.ID, r.Self)
		}
		if err := r.Docker.NetworkRemove(ctx, n.ID); err != nil {
			return err
		}
	}
	r.logf("%s: removed its machine", sandbox)
	if len(cs) == 0 && len(forkRef) > 0 && IsForkRef(forkRef[0]) {
		if id := r.forkMade(forkRef[0], sandbox); id != "" {
			images = append(images, id)
		}
	}
	// A fork's image goes with the last machine that used it (fork.go).
	dropped := false
	for _, id := range images {
		dropped = r.dropForkImage(ctx, id) || dropped
	}
	if dropped {
		go r.changed()
	}
	return nil
}

// Machines lists this node's machines and their states, for hello.
func (r *Runtime) Machines(ctx context.Context) ([]Machine, error) {
	if r.NodeID == "" {
		return []Machine{}, nil
	}
	cs, err := r.Docker.Containers(ctx, r.labels(LabelRole+"=machine")...)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, c := range cs {
		id := c.Labels[LabelSandbox]
		if !sandboxID.MatchString(id) {
			continue
		}
		m := Machine{ID: id, State: "stopped"}
		if c.State == "running" {
			m.State = "running"
		} else {
			m.Note = r.note(id) // why the agent stopped it, if it did
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Target is where streams reach a running machine.
func (r *Runtime) Target(ctx context.Context, sandbox string) (Target, bool, error) {
	c, err := r.container(ctx, sandbox)
	if err != nil || c == nil {
		return Target{}, false, err
	}
	i := r.describe(c, sandbox)
	return Target{Container: c.ID, Address: i.Address}, c.State.Running, nil
}

// Watch follows Docker's events for this node's machines, calling OnState
// for each start and stop, until ctx ends. A broken stream is followed again.
func (r *Runtime) Watch(ctx context.Context) {
	for attempt := 0; ctx.Err() == nil; attempt++ {
		t0 := time.Now()
		err := r.Docker.Events(ctx, func(e Event) {
			id := e.Actor.Attributes[LabelSandbox]
			if e.Actor.Attributes[LabelRole] != "machine" || !sandboxID.MatchString(id) || r.OnState == nil {
				return
			}
			switch e.Action {
			case "start":
				r.forgetNote(id)
				r.OnState(Machine{ID: id, State: "running"})
			case "die":
				r.OnState(Machine{ID: id, State: "stopped", Note: r.note(id)})
			case "oom":
				r.logf("%s: its machine ran out of memory", id)
			}
		}, r.labels(LabelRole+"=machine")...)
		if ctx.Err() != nil {
			return
		}
		if time.Since(t0) > time.Minute {
			attempt = 0
		}
		d := Backoff(attempt, nil)
		r.logf("Docker's event stream ended (%v); following it again in %v", err, d.Round(time.Millisecond))
		sleepCtx(ctx, d)
	}
}

// Sweep removes what an earlier self-test or check left behind (the agent
// died during one).
func (r *Runtime) Sweep(ctx context.Context) {
	for _, role := range []string{"probe", "check"} {
		cs, _ := r.Docker.Containers(ctx, r.labels(LabelRole+"="+role)...)
		for _, c := range cs {
			r.Docker.ContainerRemove(ctx, c.ID)
		}
		ns, _ := r.Docker.Networks(ctx, r.labels(LabelRole+"="+role)...)
		for _, n := range ns {
			if r.Self != "" {
				r.Docker.NetworkDisconnect(ctx, n.ID, r.Self)
			}
			r.Docker.NetworkRemove(ctx, n.ID)
		}
	}
}
