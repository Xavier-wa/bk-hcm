/*
 * TencentBlueKing is pleased to support the open source community by making
 * 蓝鲸智云 - 混合云管理平台 (BlueKing - Hybrid Cloud Management System) available.
 * Copyright (C) 2022 THL A29 Limited,
 * a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on
 * an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND,
 * either express or implied. See the License for the
 * specific language governing permissions and limitations under the License.
 *
 * We undertake not to change the open source license (MIT license) applicable
 *
 * to the current version of the project delivered to anyone in the future.
 */

package tfruntime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"hcm/cmd/hc-service/logics/tfruntime/executor"
	"hcm/pkg/cc"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/logs"
	"hcm/pkg/runtime/shutdown"

	"github.com/hashicorp/go-plugin"
)

var allowedTFLogs = map[string]struct{}{
	"TRACE": {},
	"DEBUG": {},
	"INFO":  {},
	"WARN":  {},
	"ERROR": {},
}

var errPluginStarted = fmt.Errorf("plugin process has already been started")

// ProcessManager owns one plugin process.
type ProcessManager struct {
	mu           sync.Mutex
	shutdownOnce sync.Once
	stopOnce     sync.Once
	// stopped is closed after Close finishes, so the shutdown watch can return.
	stopped chan struct{}

	// name is written into log lines and used as the plugin log directory name.
	name string
	// path is the plugin executable.
	path string
	// args and dir are passed to the plugin command.
	args []string
	dir  string
	// tfLog is TF_LOG for the process started by this manager. Empty means ERROR.
	tfLog string

	executor             *executor.PluginExecutor
	pgid                 int
	tmpDir               string
	codec                executor.ValueCodec
	schemas              *executor.RuntimeSchemas
	disableShutdownWatch bool
	starting             bool
	// started stays set after a successful Start. Close does not clear it.
	started bool
}

// NewProcessManager returns a manager that launches the given plugin executable.
// The provider release version is not part of protocol 5, so log lines record it as unknown.
func NewProcessManager(name, path string, args []string, dir, tfLog string) *ProcessManager {
	return &ProcessManager{
		name:    name,
		path:    path,
		args:    args,
		dir:     dir,
		tfLog:   tfLog,
		stopped: make(chan struct{}),
	}
}

// SetValueCodec installs the codec used to encode config and state.
// It does not change NewProcessManager's parameters. A codec set before Start
// is copied onto the executor. A codec set after Start replaces the live one.
func (m *ProcessManager) SetValueCodec(codec executor.ValueCodec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codec = codec
	if m.executor != nil {
		m.executor.SetCodec(codec)
	}
}

// SetSchemas installs shared read-only protocol schemas onto the executor.
// Schemas set before Start are copied onto the executor once launched.
func (m *ProcessManager) SetSchemas(schemas *executor.RuntimeSchemas) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.schemas = schemas
	if m.executor != nil && schemas != nil {
		m.executor.SetSchemas(schemas)
	}
}

// DisableShutdownWatch prevents Start from registering a global shutdown watcher.
func (m *ProcessManager) DisableShutdownWatch() {
	m.mu.Lock()
	m.disableShutdownWatch = true
	m.mu.Unlock()
}

// Start launches this manager's plugin process once. Another call returns an
// error and does not create a plugin.Client. This manager stops the process
// in Close.
func (m *ProcessManager) Start(ctx context.Context) (executor.Executor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.path == "" {
		return nil, fmt.Errorf("plugin executable path is empty")
	}
	if err := m.beginStart(); err != nil {
		return nil, err
	}
	succeeded := false
	defer func() {
		if succeeded {
			return
		}
		m.mu.Lock()
		m.starting = false
		m.mu.Unlock()
	}()

	exec, pgid, tmpDir, err := m.launch(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.executor = exec
	m.pgid = pgid
	m.tmpDir = tmpDir
	exec.SetCodec(m.codec)
	if m.schemas != nil {
		exec.SetSchemas(m.schemas)
	}
	m.starting = false
	m.started = true
	watchShutdown := !m.disableShutdownWatch
	m.mu.Unlock()
	succeeded = true
	if watchShutdown {
		m.watchShutdown()
	}
	return exec, nil
}

func (m *ProcessManager) beginStart() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.starting {
		return errPluginStarted
	}
	m.starting = true
	return nil
}

func (m *ProcessManager) launch(ctx context.Context) (*executor.PluginExecutor, int, string, error) {
	tmpDir, err := newPluginTempDir()
	if err != nil {
		return nil, 0, "", fmt.Errorf("create plugin temp dir failed: %w", err)
	}
	cleanupDir := true
	defer func() {
		if cleanupDir {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	env, err := pluginEnv(m.tfLog, tmpDir)
	if err != nil {
		return nil, 0, "", err
	}
	cmd := exec.Command(m.path, m.args...)
	cmd.Dir = m.dir
	if cmd.Dir == "" {
		cmd.Dir = tmpDir
	}
	cmd.Env = env
	setProcessGroup(cmd)

	// TODO version 应该来自 GetSchema
	sink, err := newPluginLogs(m.name, "")
	if err != nil {
		return nil, 0, "", err
	}
	minPort, maxPort := pluginPorts()
	cfg := newPluginClientConfig(cmd, minPort, maxPort)
	cfg.Stderr = sink.serviceWriter()
	cfg.SyncStdout = sink.stdout
	cfg.SyncStderr = sink.stderr
	cfg.Logger = sink.logger()
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			_ = sink.Close()
			return nil, 0, "", context.DeadlineExceeded
		}
		cfg.StartTimeout = remaining
	}

	client := plugin.NewClient(cfg)
	exec, err := connectPlugin(ctx, client, sink)
	if err != nil {
		if cmd.Process != nil {
			killProcessGroup(cmd.Process.Pid)
		}
		client.Kill()
		_ = sink.Close()
		return nil, 0, "", err
	}
	pgid := 0
	if cmd.Process != nil {
		pgid = cmd.Process.Pid
	}
	// TODO version 应该来自 GetSchema
	exec.Attach(client, sink, m.name, "")
	cleanupDir = false
	return exec, pgid, tmpDir, nil
}

func connectPlugin(ctx context.Context, client *plugin.Client, sink *pluginLogs) (*executor.PluginExecutor, error) {
	rpcClient, err := client.Client()
	if err != nil {
		return nil, err
	}
	if client.NegotiatedVersion() != constant.TFPluginProtocolVersion {
		version := client.NegotiatedVersion()
		return nil, fmt.Errorf("negotiated plugin protocol %d, want %d", version, constant.TFPluginProtocolVersion)
	}
	pid, err := pluginPID(client)
	if err != nil {
		return nil, err
	}
	if err = sink.setPID(pid); err != nil {
		return nil, err
	}
	raw, err := rpcClient.Dispense(constant.TFPluginProviderName)
	if err != nil {
		return nil, err
	}
	executor, ok := raw.(*executor.PluginExecutor)
	if !ok {
		return nil, fmt.Errorf("plugin %s returned %T", constant.TFPluginProviderName, raw)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return executor, nil
}

func pluginPID(client *plugin.Client) (string, error) {
	reattach := client.ReattachConfig()
	if reattach == nil || reattach.Addr == nil || reattach.Addr.Network() != "unix" {
		return "", fmt.Errorf("plugin connection is not a local unix socket")
	}
	pid := client.ID()
	if pid == "" && reattach.Pid > 0 {
		pid = strconv.Itoa(reattach.Pid)
	}
	return pid, nil
}

// Exited reports whether this manager's plugin process has actually exited.
func (m *ProcessManager) Exited() bool {
	m.mu.Lock()
	exec := m.executor
	m.mu.Unlock()
	return exec != nil && exec.Exited()
}

// CheckHealth reports whether the plugin gRPC connection is still healthy.
// It fails when the process is not running or Ping fails. The wait is bounded by tfPlugin.healthCheckTimeout.
func (m *ProcessManager) CheckHealth() error {
	m.mu.Lock()
	exec := m.executor
	m.mu.Unlock()
	if exec == nil {
		return fmt.Errorf("plugin %s process is not running", m.name)
	}
	return exec.CheckHealth(cc.HCService().TFPlugin.HealthCheckTimeout)
}

// Close stops this manager's process. It returns immediately when none is running.
func (m *ProcessManager) Close() error {
	return m.CloseWithTimeout(0)
}

// CloseWithTimeout stops this manager's process, waiting at most grace for in-flight RPCs.
// The temporary directory is removed once process exit is confirmed.
func (m *ProcessManager) CloseWithTimeout(grace time.Duration) error {
	m.mu.Lock()
	exec := m.executor
	pgid := m.pgid
	tmpDir := m.tmpDir
	m.mu.Unlock()
	if exec == nil {
		return nil
	}
	err := exec.CloseWithTimeout(grace)
	if pgid > 0 {
		killProcessGroup(pgid)
	}
	if exec.Exited() && tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	m.markStopped()
	return err
}

func (m *ProcessManager) detach(exec *executor.PluginExecutor) {
	m.mu.Lock()
	if m.executor == exec {
		m.executor = nil
	}
	m.mu.Unlock()
}

func (m *ProcessManager) markStopped() {
	m.stopOnce.Do(func() { close(m.stopped) })
}

func newPluginTempDir() (string, error) {
	base := "/tmp"
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		base = os.TempDir()
	}
	tmpDir := filepath.Join(base, "iac-plugin")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(tmpDir, "")
}

// pluginEnv builds the explicit environment for one plugin process.
// It does not copy os.Environ. go-plugin appends the magic cookie itself.
func pluginEnv(tfLog, tmpDir string) ([]string, error) {
	level := tfLog
	if level == "" {
		level = "ERROR"
	}
	if _, ok := allowedTFLogs[level]; !ok {
		return nil, fmt.Errorf("invalid TF_LOG %q", tfLog)
	}

	env := make([]string, 0, 4)
	if value, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+value)
	}
	if tmpDir != "" {
		env = append(env, "TMPDIR="+tmpDir)
	} else if value, ok := os.LookupEnv("TMPDIR"); ok {
		env = append(env, "TMPDIR="+value)
	}
	env = append(env,
		"TF_LOG="+level,
		"PLUGIN_PROTOCOL_VERSIONS="+strconv.Itoa(constant.TFPluginProtocolVersion),
	)
	return env, nil
}

// pluginPorts returns the configured PLUGIN_MIN_PORT / PLUGIN_MAX_PORT range.
func pluginPorts() (uint, uint) {
	cfg := cc.HCService().TFPlugin
	return cfg.MinPort, cfg.MaxPort
}

// watchShutdown closes this process when hc-service shuts down.
// Close also wakes the goroutine, so it does not stay blocked on the shutdown signal.
func (m *ProcessManager) watchShutdown() {
	m.shutdownOnce.Do(func() {
		notifier := shutdown.AddNotifier()
		go func() {
			select {
			case <-notifier.Signal:
				if err := m.Close(); err != nil {
					logs.Errorf("close plugin on shutdown: plugin=%s err=%v", m.name, err)
				}
				notifier.Done()
			case <-m.stopped:
				notifier.Cancel()
			}
		}()
	})
}
