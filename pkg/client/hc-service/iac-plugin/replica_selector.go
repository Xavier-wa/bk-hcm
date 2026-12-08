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

package iacplugin

import (
	"cmp"
	"context"
	"errors"
	"hash/fnv"
	"math/rand/v2"
	"net"
	"slices"
	"time"

	coreplugin "hcm/pkg/api/core/plugin"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/logs"

	etcd3 "go.etcd.io/etcd/client/v3"
)

// replicaSelector 基于独立的 etcd 快照视图为北向请求选择目标副本，并在未执行时换副本重试。
// 找不到目标插件的进程池快照时（如 HTTP 插件或冷启动阶段），自动落回轮询兜底且不触发配置 key 解析。
type replicaSelector struct {
	view   *snapshotView
	cli    *etcd3.Client
	cancel context.CancelFunc
	done   chan struct{}
}

func newReplicaSelector(cfg etcd3.Config) (*replicaSelector, error) {
	cli, err := etcd3.New(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &replicaSelector{
		view:   newSnapshotView(),
		cli:    cli,
		cancel: cancel,
		done:   make(chan struct{}),
	}

	rev, err := loadSnapshots(ctx, cli, s.view)
	if err != nil {
		logs.Warnf("initial load iac plugin pool snapshots failed, will retry in background, err: %v", err)
	}
	go func() {
		defer close(s.done)
		watchSnapshots(ctx, cli, s.view, rev)
	}()
	return s, nil
}

// Close 停止后台快照监听并关闭独立 etcd 客户端。
func (s *replicaSelector) Close() {
	if s == nil {
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.done != nil {
		<-s.done
	}
	if s.cli != nil {
		if err := s.cli.Close(); err != nil {
			logs.Warnf("close iac plugin replica selector etcd client failed, err: %v", err)
		}
	}
}

// Do 为北向插件请求选择目标副本并执行发送；无快照插件走轮询兜底，有快照插件解析配置 key 后按优先级选址并在未执行时重试。
func (s *replicaSelector) Do(ctx context.Context, servers []string, plugin string, resolveKeys keyResolver,
	attempt attemptFunc) error {

	if len(servers) == 0 {
		return errf.Newf(errf.IaCPluginPoolNotExecuted, "no hc-service replica can serve plugin %s", plugin)
	}

	// 找不到该插件的进程池快照时直接发往 servers[0]（APIDiscovery.GetServers 已按请求轮转，HTTP 插件天然落入此处，不触发 GetTFConfigKeys）。
	if !hasPluginSnapshot(s.view.latestByURL(), servers, plugin) {
		header, err := attempt(servers[0], false)
		s.view.applyHeader(header)
		return err
	}

	target, err := resolveKeys(ctx)
	if err != nil {
		return err
	}

	deadline := time.Now().Add(constant.IaCPluginReplicaRetryWindow)
	backoffBase := constant.IaCPluginReplicaBackoffMin
	var lastErr error

	for {
		done, roundErr := s.tryRound(ctx, servers, target, deadline, attempt, lastErr)
		if done {
			return roundErr
		}
		lastErr = roundErr

		var ok bool
		backoffBase, ok, err = waitBackoff(ctx, deadline, backoffBase)
		if !ok {
			if err != nil {
				return err
			}
			if lastErr != nil {
				return lastErr
			}
			return errf.Newf(errf.IaCPluginPoolNotExecuted, "no hc-service replica can serve plugin %s", plugin)
		}
	}
}

// tryRound 执行单轮副本尝试：先按常规优先级逐个尝试未试过的副本，全部被拒后放开全候选集触发一次腾位。
// 返回 done=true 表示已得到最终结果（成功、业务错误、超时或取消）；done=false 时 err 为本轮最后一次未执行错误。
func (s *replicaSelector) tryRound(ctx context.Context, servers []string, target routeTarget,
	deadline time.Time, attempt attemptFunc, lastErr error) (bool, error) {

	tried := make(map[string]struct{}, len(servers))
	for {
		if err := retryStopped(ctx, deadline, lastErr); err != nil {
			return true, err
		}
		url := pickReplica(s.view.latestByURL(), servers, tried, target)
		if url == "" {
			break
		}

		header, callErr := attempt(url, false)
		s.view.applyHeader(header)
		if callErr == nil || !isReplicaNotExecuted(callErr) {
			return true, callErr
		}
		lastErr = callErr
		tried[url] = struct{}{}
	}

	if err := retryStopped(ctx, deadline, lastErr); err != nil {
		return true, err
	}
	if drainURL := pickDrainReplica(s.view.latestByURL(), servers, target); drainURL != "" {
		header, callErr := attempt(drainURL, true)
		s.view.applyHeader(header)
		if callErr == nil || !isReplicaNotExecuted(callErr) {
			return true, callErr
		}
		lastErr = callErr
	}
	return false, lastErr
}

func retryStopped(ctx context.Context, deadline time.Time, lastErr error) error {
	if lastErr != nil && time.Now().After(deadline) {
		return lastErr
	}
	return ctx.Err()
}

// waitBackoff 按 Equal Jitter 指数退避等待下一轮重试，超出重试窗口或 ctx 取消时返回 ok=false。
func waitBackoff(ctx context.Context, deadline time.Time, base time.Duration) (time.Duration, bool, error) {
	half := base / 2
	backoff := half + rand.N(base-half)
	nextBase := min(base*2, constant.IaCPluginReplicaBackoffMax)
	if backoff > time.Until(deadline) {
		return nextBase, false, nil
	}
	select {
	case <-ctx.Done():
		return nextBase, false, ctx.Err()
	case <-time.After(backoff):
		return nextBase, true, nil
	}
}

func hasPluginSnapshot(snaps map[string]*coreplugin.ReplicaSnapshot, servers []string, plugin string) bool {
	for _, url := range servers {
		snap := snaps[url]
		if snap == nil {
			continue
		}
		if _, ok := snap.Pools[plugin]; ok {
			return true
		}
	}
	return false
}

type replicaCandidate struct {
	url           string
	hasSnap       bool
	hasPool       bool
	totalRequests int
	pool          coreplugin.PoolSnapshot
}

func buildCandidates(snaps map[string]*coreplugin.ReplicaSnapshot, servers []string,
	plugin string) []replicaCandidate {

	candidates := make([]replicaCandidate, 0, len(servers))
	for _, url := range servers {
		c := replicaCandidate{url: url}
		if snap := snaps[url]; snap != nil {
			c.hasSnap = true
			c.totalRequests = snap.TotalRequests
			if pool, ok := snap.Pools[plugin]; ok {
				c.hasPool = true
				c.pool = pool
			}
		}
		candidates = append(candidates, c)
	}
	return candidates
}

// pickReplica 按业务优先级从本轮未试过的副本中选出一个常规可用目标：
// 同身份复用（不受过载过滤影响）→ 过载过滤后的空闲/空槽候选（同实例空闲 → 空槽 HRW → 跨实例空闲 HRW）→
// 过滤后无候选时取消过载过滤再试一遍 → 无快照新副本。
func pickReplica(snaps map[string]*coreplugin.ReplicaSnapshot, servers []string, tried map[string]struct{},
	target routeTarget) string {

	all := buildCandidates(snaps, servers, target.plugin)
	untried := make([]replicaCandidate, 0, len(all))
	for _, c := range all {
		if _, skip := tried[c.url]; !skip {
			untried = append(untried, c)
		}
	}
	if len(untried) == 0 {
		return ""
	}

	// 同身份复用，不受过载过滤影响。
	if url := pickSameConfig(untried, target.providerConfigKey); url != "" {
		return url
	}

	// 同实例空闲 / 空槽 / 跨实例空闲应用过载过滤；若过滤后无候选，取消过滤再试一遍。
	filtered := filterOverloaded(untried, all)
	if url := pickIdleOrFreeReplica(filtered, target); url != "" {
		return url
	}

	// 尝试被过滤掉的副本
	if len(filtered) < len(untried) {
		if url := pickIdleOrFreeReplica(untried, target); url != "" {
			return url
		}
	}

	return pickUnknownSnapshot(untried)
}

func pickIdleOrFreeReplica(candidates []replicaCandidate, target routeTarget) string {
	if url := pickSameInstanceIdle(candidates, target.providerInsKey); url != "" {
		return url
	}
	if url := pickFreeSlot(candidates, target.providerConfigKey); url != "" {
		return url
	}
	return pickOtherInstanceIdle(candidates, target.providerConfigKey)
}

// pickDrainReplica 在全候选集（不受 tried 与过载过滤限制）中选负载最低且可腾位的副本。
func pickDrainReplica(snaps map[string]*coreplugin.ReplicaSnapshot, servers []string, target routeTarget) string {
	all := buildCandidates(snaps, servers, target.plugin)
	return pickDrainTarget(all, target.providerConfigKey)
}

// filterOverloaded 按全体在线副本均值过滤总并发达到阈值且高于均值 1.25 倍的过载副本（用于空闲与空槽选址）。
func filterOverloaded(untried, all []replicaCandidate) []replicaCandidate {
	total, count := 0, 0
	for _, c := range all {
		if c.hasSnap {
			total += c.totalRequests
			count++
		}
	}
	if count <= 1 {
		return untried
	}

	filtered := make([]replicaCandidate, 0, len(untried))
	for _, c := range untried {
		if c.hasSnap && c.totalRequests >= constant.IaCPluginReplicaOverloadMinRequests &&
			c.totalRequests*4*count > total*5 {
			continue
		}
		filtered = append(filtered, c)
	}
	return filtered
}

// pickSameConfig 优先选已就绪或准备中同身份副本，按 inflight 从高到低 → HRW 得分排序。
func pickSameConfig(candidates []replicaCandidate, cfgKey string) string {
	if cfgKey == "" {
		return ""
	}
	var bestURL string
	bestInflight := -1
	var bestScore uint64
	for _, c := range candidates {
		if !c.hasPool {
			continue
		}
		inflight, ok := c.pool.Identities[cfgKey]
		if !ok {
			continue
		}
		score := rendezvousScore(cfgKey, c.url)
		if bestURL == "" || cmp.Or(cmp.Compare(inflight, bestInflight), cmp.Compare(score, bestScore)) > 0 {
			bestURL, bestInflight, bestScore = c.url, inflight, score
		}
	}
	return bestURL
}

// pickSameInstanceIdle 选择存在同实例空闲可重配进程的副本，按总并发从低到高 → HRW 得分排序。
func pickSameInstanceIdle(candidates []replicaCandidate, insKey string) string {
	if insKey == "" {
		return ""
	}
	var bestURL string
	var bestReqs int
	var bestScore uint64
	for _, c := range candidates {
		if !c.hasPool || !slices.Contains(c.pool.IdleInstances, insKey) {
			continue
		}
		score := rendezvousScore(insKey, c.url)
		if bestURL == "" || cmp.Or(cmp.Compare(bestReqs, c.totalRequests), cmp.Compare(score, bestScore)) > 0 {
			bestURL, bestReqs, bestScore = c.url, c.totalRequests, score
		}
	}
	return bestURL
}

// pickFreeSlot 选择有未绑定空闲/预热进程或剩余槽位的副本，纯按 HRW 得分排序，使同身份并发冷启动收敛到同一副本。
func pickFreeSlot(candidates []replicaCandidate, cfgKey string) string {
	var bestURL string
	var bestScore uint64
	for _, c := range candidates {
		if !c.hasPool || c.pool.IdleProcess <= 0 {
			continue
		}
		score := rendezvousScore(cfgKey, c.url)
		if bestURL == "" || score > bestScore {
			bestURL, bestScore = c.url, score
		}
	}
	return bestURL
}

// pickOtherInstanceIdle 选择存在其他实例空闲进程的副本用于跨实例置换，纯按 HRW 得分排序。
func pickOtherInstanceIdle(candidates []replicaCandidate, cfgKey string) string {
	var bestURL string
	var bestScore uint64
	for _, c := range candidates {
		if !c.hasPool || len(c.pool.IdleInstances) == 0 {
			continue
		}
		score := rendezvousScore(cfgKey, c.url)
		if bestURL == "" || score > bestScore {
			bestURL, bestScore = c.url, score
		}
	}
	return bestURL
}

// pickUnknownSnapshot 选择尚未上报快照的在线副本（如刚扩容的新副本）。
func pickUnknownSnapshot(candidates []replicaCandidate) string {
	for _, c := range candidates {
		if !c.hasSnap {
			return c.url
		}
	}
	return ""
}

// pickDrainTarget 选择具备腾位资格的副本，按总并发从低到高 → HRW 得分排序。
func pickDrainTarget(candidates []replicaCandidate, cfgKey string) string {
	var bestURL string
	var bestReqs int
	var bestScore uint64
	for _, c := range candidates {
		if !c.hasPool || !c.pool.Drainable {
			continue
		}
		score := rendezvousScore(cfgKey, c.url)
		if bestURL == "" || cmp.Or(cmp.Compare(bestReqs, c.totalRequests), cmp.Compare(score, bestScore)) > 0 {
			bestURL, bestReqs, bestScore = c.url, c.totalRequests, score
		}
	}
	return bestURL
}

func rendezvousScore(key, url string) uint64 {
	if key == "" {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(url))
	return h.Sum64()
}

// isReplicaNotExecuted 判断错误是否表示目标副本确定未执行本次请求（进程池忙或建连失败）。
func isReplicaNotExecuted(err error) bool {
	var ef *errf.ErrorF
	if errors.As(err, &ef) {
		return ef.Code == errf.IaCPluginPoolNotExecuted
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}
