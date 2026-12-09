//go:build integration && linux

package cli

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func buildBinary(t *testing.T, output, pkg string) {
	t.Helper()
	build := exec.Command("go", "build", "-trimpath", "-o", output, pkg)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, out)
	}
}

// serveLogs collects the stderr of serve while a test reads it.
type serveLogs struct {
	mu    sync.Mutex
	lines bytes.Buffer
	done  chan struct{}
}

func (l *serveLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

// startServe runs serve with the example plugin and returns it once the
// plugin is loaded, with the PID of the plugin process.
func startServe(t *testing.T, binary, pluginsDir, databaseURL string, extraEnv ...string) (*exec.Cmd, int, *serveLogs) {
	t.Helper()
	serve := exec.Command(binary, "serve")
	serve.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"RAG_ENVIRONMENT=development",
		"RAG_HTTP_ADDRESS=127.0.0.1:0",
		// Serve records the default grants of a plugin before serving it, so
		// the schema must be current.
		"RAG_DATABASE_AUTO_MIGRATE=true",
		"RAG_DATABASE_URL=" + databaseURL,
		"RAG_DATABASE_MIGRATION_URL=" + databaseURL,
		"RAG_PROVISIONING_DATABASE_URL=" + databaseURL,
		"RAG_WEBHOOK_DATABASE_URL=" + databaseURL,
		"RAG_PLUGINS_DIR=" + pluginsDir,
	}
	serve.Env = append(serve.Env, extraEnv...)
	stderr, err := serve.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if serve.ProcessState == nil {
			_ = serve.Process.Kill()
			_ = serve.Wait()
		}
	})

	logs := &serveLogs{done: make(chan struct{})}
	loaded := make(chan struct{})
	go func() {
		defer close(logs.done)
		scanner := bufio.NewScanner(stderr)
		signaled := false
		for scanner.Scan() {
			logs.mu.Lock()
			logs.lines.WriteString(scanner.Text() + "\n")
			logs.mu.Unlock()
			if !signaled && strings.Contains(scanner.Text(), `msg="plugin loaded" plugin=example`) {
				signaled = true
				close(loaded)
			}
		}
	}()
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatalf("plugin not loaded:\n%s", logs.String())
	}
	child := childOf(t, serve.Process.Pid)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	return serve, child, logs
}

func childOf(t *testing.T, parent int) int {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		t.Fatal(err)
	}
	for _, stat := range stats {
		data, err := os.ReadFile(stat)
		if err != nil {
			continue
		}
		// The command name may contain spaces; the fields follow its ")".
		fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(fields) > 1 && fields[1] == strconv.Itoa(parent) {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(stat)))
			return pid
		}
	}
	t.Fatalf("no child process of %d", parent)
	return 0
}

// waitGone waits until pid has exited; a zombie awaiting its reaper counts.
func waitGone(t *testing.T, pid int, logs *serveLogs) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return
		}
		if fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("plugin process %d still runs:\n%s", pid, logs.String())
}

func TestServeRunsPluginsWithoutTheHostEnvironment(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	dir := t.TempDir()
	pluginsDir := filepath.Join(dir, "plugins")
	binary := filepath.Join(dir, "rag")
	buildBinary(t, binary, "../../cmd/rag")
	buildBinary(t, filepath.Join(pluginsDir, "example"), "../../plugins/example")

	t.Run("environment and SIGTERM", func(t *testing.T) {
		serve, child, logs := startServe(t, binary, pluginsDir, databaseURL,
			"RAG_PLUGIN_EXAMPLE__API_TOKEN=example-token",
			"RAG_PLUGIN_OTHER__API_TOKEN=other-token")
		environ, err := os.ReadFile("/proc/" + strconv.Itoa(child) + "/environ")
		if err != nil {
			t.Fatal(err)
		}
		variables := map[string]bool{}
		for _, variable := range bytes.Split(environ, []byte{0}) {
			variables[string(variable)] = true
		}
		// Never print the environment: it would hold the database URL.
		if bytes.Contains(environ, []byte("RAG_")) || bytes.Contains(environ, []byte(databaseURL)) {
			t.Fatal("the plugin inherited a host variable")
		}
		if !variables["API_TOKEN=example-token"] || bytes.Contains(environ, []byte("other-token")) {
			t.Fatal("the plugin did not receive its own variable only")
		}
		if !strings.Contains(logs.String(), `msg="plugin variables ignored, no plugin has their name" plugin=other`) {
			t.Fatalf("unclaimed variable not reported:\n%s", logs.String())
		}
		if !bytes.Contains(environ, []byte("PLUGIN_LOG_LEVEL=INFO")) {
			t.Fatal("the plugin did not receive PLUGIN_LOG_LEVEL")
		}
		if err := serve.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		<-logs.done
		if err := serve.Wait(); err != nil {
			t.Fatalf("serve exit: %v\n%s", err, logs.String())
		}
		if !strings.Contains(logs.String(), `msg="plugins stopped" count=1`) {
			t.Fatalf("plugins not stopped by Shutdown:\n%s", logs.String())
		}
		waitGone(t, child, logs)
	})

	t.Run("SIGKILL of the host", func(t *testing.T) {
		serve, child, logs := startServe(t, binary, pluginsDir, databaseURL)
		if err := serve.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		waitGone(t, child, logs)
	})
}
