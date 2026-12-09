// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/integration/fixture"
	"github.com/ellanetworks/core/internal/tester/scenarios"
)

const (
	splitComposeDir  = "compose/split-upf"
	splitComposeFile = "compose.yaml"
	splitUPFPath     = "api/v1/integrations/upfs"
	workerAN3        = "10.3.0.41"
	workerBN3        = "10.3.0.42"
	workerAN6        = "10.6.0.41"
)

type splitEnv struct {
	t   *testing.T
	ctx context.Context
	dc  *DockerClient
	dir string
}

func newSplitEnv(t *testing.T) *splitEnv {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("ELLA_SPLIT_DIR", dir)

	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	t.Cleanup(cancel)

	dc, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = dc.Close() })
	dc.ComposeDownWithFile(ctx, splitComposeDir, splitComposeFile)

	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		if t.Failed() {
			captureClusterLogs(t, dc, splitComposeDir, []string{"core-a", "core-b", "local-core", "worker-a", "worker-b", "router", "gobgp"}, true)
		}

		dc.ComposeDownWithFile(cleanup, splitComposeDir, splitComposeFile)
	})

	return &splitEnv{t: t, ctx: ctx, dc: dc, dir: dir}
}

func (e *splitEnv) stage(service, file, contents string) {
	e.t.Helper()

	dir := filepath.Join(e.dir, service)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *splitEnv) start(services ...string) {
	e.t.Helper()

	if err := e.dc.ComposeUpServicesWithFile(e.ctx, splitComposeDir, splitComposeFile, services...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *splitEnv) container(service string) string {
	e.t.Helper()

	id, err := e.dc.ResolveComposeContainer(e.ctx, "split-upf", service)
	if err != nil {
		e.t.Fatal(err)
	}

	return id
}

func (e *splitEnv) exec(container string, args ...string) string {
	e.t.Helper()

	out, err := e.dc.Exec(e.ctx, container, args, false, 15*time.Second, nil)
	if err != nil {
		e.t.Fatalf("%v: %v\n%s", args, err, out)
	}

	return out
}

func (e *splitEnv) await(timeout time.Duration, what string, check func() error) {
	e.t.Helper()

	ctx, cancel := context.WithTimeout(e.ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		err := check()
		if err == nil {
			return
		}

		select {
		case <-ctx.Done():
			e.t.Fatalf("waiting for %s: %v", what, err)
		case <-ticker.C:
		}
	}
}

const splitLogging = "logging:\n  system: {level: debug, output: stdout}\n  audit: {output: stdout}\n"

func (e *splitEnv) core(service, address string, cluster, local bool) {
	e.t.Helper()

	mode, datapathInterfaces := "control-plane", ""
	if local {
		mode = "all-in-one"
		datapathInterfaces = "  n3: {name: n3}\n  n6: {name: n6}\n"
	}

	conf := fmt.Sprintf(`mode: %s
%sdb: {path: /data/core.db}
interfaces:
  n2: {address: %s}
  api: {address: %s, port: 5002}
%sdatapath: {attach-mode: xdp-generic, max-sessions: 8}
upf-link: {listen: "0.0.0.0:9443", disconnected-limit: 30s, allowed-upfs: [worker-a, worker-b]}
`, mode, splitLogging, address, address, datapathInterfaces)
	if cluster {
		conf += fmt.Sprintf("cluster:\n  enabled: true\n  bind-address: %q\n", address+":7000")
	}

	e.stage(service, "core.yaml", conf)
}

func (e *splitEnv) enroll(cl *client.Client, name, enrollment string) {
	e.t.Helper()

	var invitation struct{ Token string }
	if err := splitUPFRequest(e.ctx, cl, http.MethodPost, "", map[string]string{"name": name}, &invitation); err != nil {
		e.t.Fatal(err)
	}

	n3, link, instance, capacity := workerAN3, "10.101.0.41", "", 8
	if name == "worker-b" {
		n3, link, capacity = workerBN3, "10.101.0.42", 16
		instance = "  network-instances:\n    - name: factory\n      n6: {name: factory}\n"
	}

	e.stage(name, "token", invitation.Token)
	e.stage(name, "core.yaml", fmt.Sprintf(`mode: user-plane
%sinterfaces:
  n3: {address: %s}
  n6: {name: n6}
%sdatapath: {attach-mode: xdp-generic, max-sessions: %d}
upf-link:
  cores: [%q]
  listen: "0.0.0.0:9444"
  advertise-address: %q
  state-dir: /data/upf
`, splitLogging, n3, instance, capacity, enrollment, link+":9444"))
	e.start(name)
}

func splitUPFRequest(ctx context.Context, cl *client.Client, method, suffix string, payload, result any) error {
	var body bytes.Buffer

	if payload != nil {
		if err := json.NewEncoder(&body).Encode(payload); err != nil {
			return err
		}
	}

	resp, err := cl.Requester.Do(ctx, &client.RequestOptions{Type: client.SyncRequest, Method: method, Path: splitUPFPath + suffix, Body: &body})
	if err != nil || result == nil {
		return err
	}

	return resp.DecodeResult(result)
}

func (e *splitEnv) workerState(cl *client.Client, name, state string) {
	e.t.Helper()

	e.await(45*time.Second, name+" to be "+state, func() error {
		var inventory struct {
			Items []struct{ Name, State string }
		}
		if err := splitUPFRequest(e.ctx, cl, http.MethodGet, "", nil, &inventory); err != nil {
			return err
		}

		for _, item := range inventory.Items {
			if item.Name == name && item.State == state {
				return nil
			}
		}

		return fmt.Errorf("inventory: %+v", inventory.Items)
	})
}

func (e *splitEnv) admit(cl *client.Client, name, action string) {
	e.t.Helper()

	if err := splitUPFRequest(e.ctx, cl, http.MethodPut, "/"+name+"/admission", map[string]string{"action": action}, nil); err != nil {
		e.t.Fatalf("%s %s: %v", action, name, err)
	}
}

func (e *splitEnv) client(port int) *client.Client {
	e.t.Helper()

	cl, err := newInsecureClient(fmt.Sprintf("http://127.0.0.1:%d", port))
	if err != nil {
		e.t.Fatal(err)
	}

	return cl
}

func (e *splitEnv) bootstrap(cl *client.Client, local bool) {
	e.t.Helper()

	token, err := initializeAndGetAdminToken(e.ctx, cl)
	if err != nil {
		e.t.Fatal(err)
	}

	cl.SetToken(token)
	e.await(time.Minute, "the core to be ready", func() error {
		st, err := cl.GetStatus(e.ctx)
		if err != nil || !st.Ready {
			return fmt.Errorf("core status: %+v, %v", st, err)
		}

		want := ""
		if local {
			want = "xdp-generic"
		}

		if st.DatapathAttachMode != want {
			return fmt.Errorf("datapath attach mode %q, want %q", st.DatapathAttachMode, want)
		}

		return nil
	})

	fx := fixture.New(e.t, e.ctx, cl)
	fx.OperatorDefault()
	fx.Profile(fixture.DefaultProfileSpec())
	fx.Slice(fixture.DefaultSliceSpec())
	fx.DataNetwork(fixture.DefaultDataNetworkSpec())
	fx.Policy(fixture.DefaultPolicySpec())
}

func (e *splitEnv) subscriber(cl *client.Client, n int) string {
	e.t.Helper()

	imsi := fmt.Sprintf("00101727124%04d", 7000+n)
	fixture.New(e.t, e.ctx, cl).Apply(scenarios.FixtureSpec{Subscribers: []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(imsi, "")}})

	return imsi
}

type splitUE struct {
	imsi, tunnel, ip string
	stop             func()
}

func (e *splitEnv) session(cl *client.Client, imsi string) (client.Session, error) {
	sub, err := cl.GetSubscriber(e.ctx, &client.GetSubscriberOptions{ID: imsi})
	if err != nil {
		return client.Session{}, err
	}

	for _, session := range sub.Sessions {
		if session.System == "5G" {
			return session, nil
		}
	}

	return client.Session{}, nil
}

func (e *splitEnv) hold(cl *client.Client, imsi, core, upf string, n int, extra ...string) splitUE {
	e.t.Helper()

	tester := e.container("tester")
	tunnel := fmt.Sprintf("splitue%d", n)
	n3 := fmt.Sprintf("10.3.0.%d", 60+n)
	e.exec(tester, "ip", "addr", "replace", n3+"/24", "dev", "n3")

	argv := []string{
		"core-tester", "run", "gnb/session_hold", "--imsi", imsi, "--gnb-id", fmt.Sprintf("%06x", n),
		"--ella-core-n2-address", core + ":38412", "--gnb", "gnb1,n2=10.100.0.21,n3=" + n3,
		"--tunnel", tunnel, "--expected-upf", upf, "--ip-version", "ipv4",
	}
	argv = append(argv, extra...)
	done := make(chan error, 1)

	go func() {
		_, err := e.dc.Exec(e.ctx, tester, argv, false, 6*time.Minute, nil)
		done <- err
	}()

	stop := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		_, _ = e.dc.Exec(ctx, tester, []string{"pkill", "-TERM", "-f", "core-tester run gnb/session_hold --imsi " + imsi}, false, 5*time.Second, nil)
		select {
		case err := <-done:
			if err != nil && !e.t.Failed() {
				e.t.Errorf("stop held session %s: %v", imsi, err)
			}
		case <-ctx.Done():
			e.t.Errorf("tester did not exit for %s", imsi)
		}
	})
	e.t.Cleanup(stop)

	var established client.Session

	e.await(45*time.Second, "UE "+imsi+" to establish its traffic tunnel", func() error {
		select {
		case err := <-done:
			done <- err

			e.t.Fatalf("session_hold exited before creating %s: %v", tunnel, err)
		default:
		}

		if _, err := e.dc.Exec(e.ctx, tester, []string{"ip", "link", "show", "dev", tunnel}, false, 5*time.Second, nil); err != nil {
			return err
		}

		var err error

		established, err = e.session(cl, imsi)
		if err != nil || established.IPv4Address == "" {
			return fmt.Errorf("session %+v: %v", established, err)
		}

		return nil
	})

	for _, dst := range []string{scenarios.DefaultPingDestination, "10.61.0.3"} {
		e.exec(tester, "ip", "route", "replace", dst+"/32", "dev", tunnel, "metric", strconv.Itoa(n))
	}

	return splitUE{imsi: imsi, tunnel: tunnel, ip: established.IPv4Address, stop: stop}
}

func (e *splitEnv) ping(ue splitUE, dst string, reachable bool) {
	e.t.Helper()

	tester := e.container("tester")
	e.await(20*time.Second, "expected reachability from "+ue.imsi+" to "+dst, func() error {
		out, err := e.dc.Exec(e.ctx, tester, []string{"ping", "-I", ue.tunnel, "-c", "1", "-W", "1", dst}, false, 4*time.Second, nil)
		if reachable && err == nil || !reachable && err != nil && strings.Contains(out, "100% packet loss") {
			return nil
		}

		return fmt.Errorf("reachable=%t, ping: %v\n%s", reachable, err, out)
	})
}
