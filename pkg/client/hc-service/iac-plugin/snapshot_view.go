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
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	coreplugin "hcm/pkg/api/core/plugin"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/logs"

	"go.etcd.io/etcd/api/v3/mvccpb"
	etcd3 "go.etcd.io/etcd/client/v3"
)

// snapshotView 维护各 hc-service 副本进程池快照的本地视图。
// 按 uid 保存权威快照，并在写路径重建只读的 url -> 最新快照映射，读路径零分配。
type snapshotView struct {
	mu    sync.RWMutex
	snaps map[string]*coreplugin.ReplicaSnapshot
	byURL map[string]*coreplugin.ReplicaSnapshot
}

func newSnapshotView() *snapshotView {
	return &snapshotView{snaps: make(map[string]*coreplugin.ReplicaSnapshot)}
}

// apply 合并单个副本快照，同一 uid 只接受 seq 更大的版本。
func (v *snapshotView) apply(snap *coreplugin.ReplicaSnapshot) {
	if snap == nil || snap.UID == "" {
		return
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if old, ok := v.snaps[snap.UID]; ok && old.Seq >= snap.Seq {
		return
	}
	v.snaps[snap.UID] = snap
	v.rebuildByURLLocked()
}

// remove 移除指定 uid 的快照。
func (v *snapshotView) remove(uid string) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if _, ok := v.snaps[uid]; !ok {
		return
	}
	delete(v.snaps, uid)
	v.rebuildByURLLocked()
}

// applyHeader 合并响应头 X-Pool-Snap 带回的最新副本快照，缺失或格式异常时忽略。
func (v *snapshotView) applyHeader(header http.Header) {
	value := header.Get(constant.PoolSnapshotKey)
	if value == "" {
		return
	}
	snap, err := decodeReplicaSnapshot([]byte(value))
	if err != nil {
		logs.Warnf("decode pool snapshot from response header failed, err: %v", err)
		return
	}
	v.apply(snap)
}

// replaceAll 用全量读取结果重建视图，同一 uid 保留 seq 更大者，不在结果中的 uid 被移除。
func (v *snapshotView) replaceAll(snaps []*coreplugin.ReplicaSnapshot) {
	v.mu.Lock()
	defer v.mu.Unlock()

	next := make(map[string]*coreplugin.ReplicaSnapshot, len(snaps))
	for _, snap := range snaps {
		if snap == nil || snap.UID == "" {
			continue
		}
		if old, ok := v.snaps[snap.UID]; ok && old.Seq > snap.Seq {
			snap = old
		}
		next[snap.UID] = snap
	}
	v.snaps = next
	v.rebuildByURLLocked()
}

// latestByURL 返回只读的 url -> 最新副本快照映射。
func (v *snapshotView) latestByURL() map[string]*coreplugin.ReplicaSnapshot {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.byURL
}

func (v *snapshotView) rebuildByURLLocked() {
	if len(v.snaps) == 0 {
		v.byURL = nil
		return
	}
	byURL := make(map[string]*coreplugin.ReplicaSnapshot, len(v.snaps))
	for _, snap := range v.snaps {
		if old, ok := byURL[snap.URL]; ok && old.Seq >= snap.Seq {
			continue
		}
		byURL[snap.URL] = snap
	}
	v.byURL = byURL
}

func decodeReplicaSnapshot(data []byte) (*coreplugin.ReplicaSnapshot, error) {
	snap := new(coreplugin.ReplicaSnapshot)
	if err := json.Unmarshal(data, snap); err != nil {
		return nil, err
	}
	if snap.UID == "" {
		return nil, errors.New("pool snapshot missing uid")
	}
	return snap, nil
}

// loadSnapshots 从 etcd 全量读取一次进程池快照并更新视图，返回对应 revision。
func loadSnapshots(ctx context.Context, cli *etcd3.Client, view *snapshotView) (int64, error) {
	callCtx, cancel := context.WithTimeout(ctx, constant.IaCPluginReplicaLoadTimeout)
	defer cancel()

	resp, err := cli.Get(callCtx, constant.TFPluginPoolSnapshotKeyPrefix, etcd3.WithPrefix())
	if err != nil {
		return 0, err
	}

	snaps := make([]*coreplugin.ReplicaSnapshot, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		snap, decodeErr := decodeReplicaSnapshot(kv.Value)
		if decodeErr != nil {
			logs.Warnf("decode pool snapshot failed, key: %s, err: %v", kv.Key, decodeErr)
			continue
		}
		snaps = append(snaps, snap)
	}
	view.replaceAll(snaps)
	return resp.Header.Revision, nil
}

// watchSnapshots 持续监听 etcd 进程池快照变更，断连或异常后退避重拉并重建监听。
func watchSnapshots(ctx context.Context, cli *etcd3.Client, view *snapshotView, rev int64) {
	for {
		if rev != 0 {
			watchSnapshotsFrom(ctx, cli, view, rev)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(constant.IaCPluginReplicaReloadInterval):
		}

		var err error
		if rev, err = loadSnapshots(ctx, cli, view); err != nil {
			logs.Warnf("reload iac plugin pool snapshots failed, err: %v", err)
		}
	}
}

func watchSnapshotsFrom(ctx context.Context, cli *etcd3.Client, view *snapshotView, rev int64) {
	prefix := constant.TFPluginPoolSnapshotKeyPrefix
	watchCh := cli.Watch(etcd3.WithRequireLeader(ctx), prefix, etcd3.WithPrefix(), etcd3.WithRev(rev+1))
	for resp := range watchCh {
		if err := resp.Err(); err != nil {
			logs.Warnf("watch iac plugin pool snapshots failed, err: %v", err)
			return
		}
		for _, event := range resp.Events {
			switch event.Type {
			case mvccpb.PUT:
				snap, err := decodeReplicaSnapshot(event.Kv.Value)
				if err != nil {
					logs.Warnf("decode pool snapshot failed, key: %s, err: %v", event.Kv.Key, err)
					continue
				}
				view.apply(snap)
			case mvccpb.DELETE:
				view.remove(strings.TrimPrefix(string(event.Kv.Key), prefix))
			}
		}
	}
}
