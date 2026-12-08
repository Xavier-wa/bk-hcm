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

// Package report 把本副本的进程池快照写入 etcd，供路由 SDK 读取。
package report

import (
	"context"
	"time"

	"hcm/cmd/hc-service/logics/iac-plugin/tf-plugin/pool"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/logs"
	"hcm/pkg/metrics"

	etcd3 "go.etcd.io/etcd/client/v3"
)

// Reporter 周期性地刷新进程池注册表快照并写入 etcd。使用独立的 etcd 客户端与租约，不影响服务发现。
type Reporter struct {
	cli      *etcd3.Client
	key      string
	registry *pool.PluginRegistry
	cancel   context.CancelFunc
	done     chan struct{}
}

// Start 创建 etcd 客户端并开始上报，uid 与服务注册使用的 uid 相同。
func Start(cfg etcd3.Config, uid string, registry *pool.PluginRegistry) (*Reporter, error) {
	cli, err := etcd3.New(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	r := &Reporter{
		cli:      cli,
		key:      constant.TFPluginPoolSnapshotKeyPrefix + uid,
		registry: registry,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	go r.run(ctx)
	return r, nil
}

// Stop 停止上报并撤销租约，快照 key 随之消失。
func (r *Reporter) Stop() {
	r.cancel()
	<-r.done
	if err := r.cli.Close(); err != nil {
		logs.Warnf("close pool snapshot etcd client failed, err: %v", err)
	}
}

func (r *Reporter) run(ctx context.Context) {
	defer close(r.done)

	var (
		leaseID   etcd3.LeaseID
		keepAlive <-chan *etcd3.LeaseKeepAliveResponse
		lastSeq   int64
	)
	defer func() {
		if leaseID != 0 {
			r.revoke(leaseID)
		}
	}()

	reportOnce := func() {
		if ctx.Err() != nil {
			return
		}
		if leaseID == 0 {
			id, ch, err := r.grant(ctx)
			if err != nil {
				logs.Warnf("grant pool snapshot lease failed, err: %v", err)
				metrics.IncPluginPoolSnapshotReport(constant.TFPluginPoolSnapshotReportFailure)
				return
			}
			leaseID, keepAlive, lastSeq = id, ch, 0
		}

		seq, data, err := r.registry.RefreshSnapshot()
		if err != nil {
			logs.Warnf("refresh pool snapshot failed, err: %v", err)
			metrics.IncPluginPoolSnapshotReport(constant.TFPluginPoolSnapshotReportFailure)
			return
		}
		if seq == lastSeq {
			return
		}
		if err := r.put(ctx, string(data), leaseID); err != nil {
			logs.Warnf("report pool snapshot failed, err: %v", err)
			metrics.IncPluginPoolSnapshotReport(constant.TFPluginPoolSnapshotReportFailure)
			return
		}
		lastSeq = seq
		metrics.IncPluginPoolSnapshotReport(constant.TFPluginPoolSnapshotReportSuccess)
		logs.Infof("report pool snapshot success, key: %s, seq: %d, bytes: %d", r.key, seq, len(data))
		if logs.V(3) {
			logs.Infof("report pool snapshot detail, key: %s, seq: %d, snapshot: %s", r.key, seq, data)
		}
	}

	reportOnce()

	ticker := time.NewTicker(constant.TFPluginPoolSnapshotReportInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-keepAlive:
			if ok {
				continue
			}
			leaseID, keepAlive = 0, nil
		case <-ticker.C:
		}
		reportOnce()
	}
}

func (r *Reporter) grant(ctx context.Context) (etcd3.LeaseID, <-chan *etcd3.LeaseKeepAliveResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, constant.TFPluginPoolSnapshotRequestTimeout)
	defer cancel()

	resp, err := r.cli.Grant(callCtx, constant.TFPluginPoolSnapshotLeaseTTL)
	if err != nil {
		return 0, nil, err
	}
	ch, err := r.cli.KeepAlive(ctx, resp.ID)
	if err != nil {
		r.revoke(resp.ID)
		return 0, nil, err
	}
	return resp.ID, ch, nil
}

func (r *Reporter) put(ctx context.Context, value string, leaseID etcd3.LeaseID) error {
	callCtx, cancel := context.WithTimeout(ctx, constant.TFPluginPoolSnapshotRequestTimeout)
	defer cancel()

	_, err := r.cli.Put(callCtx, r.key, value, etcd3.WithLease(leaseID))
	return err
}

func (r *Reporter) revoke(leaseID etcd3.LeaseID) {
	ctx, cancel := context.WithTimeout(context.Background(), constant.TFPluginPoolSnapshotRequestTimeout)
	defer cancel()

	if _, err := r.cli.Revoke(ctx, leaseID); err != nil {
		logs.Warnf("revoke pool snapshot lease failed, err: %v", err)
	}
}
