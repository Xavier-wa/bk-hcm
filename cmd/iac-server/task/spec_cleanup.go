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

// Package task 定义 iac-server 的定时巡检任务。
package task

import (
	"time"

	"hcm/cmd/iac-server/service/spec"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	croncore "hcm/pkg/cron/core"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/serviced"
)

// IacSpecCleanupTask 定期巡检并清理失败与超期上传残留的 IaC Spec 数据。
type IacSpecCleanupTask struct {
	client *client.ClientSet
	sd     serviced.State
}

// NewIacSpecCleanupTask 创建 IaC Spec 残留清理定时任务实例。
func NewIacSpecCleanupTask(cli *client.ClientSet, sd serviced.State) croncore.Task {
	return &IacSpecCleanupTask{
		client: cli,
		sd:     sd,
	}
}

// Name 返回定时任务名称。
func (t *IacSpecCleanupTask) Name() string {
	return string(enumor.CronTaskIacSpecCleanup)
}

// Next 按 iacSpec.cleanupIntervalSec 计算下一次巡检时间。
func (t *IacSpecCleanupTask) Next() (time.Time, error) {
	intervalSec := cc.IacServer().IacSpec.CleanupIntervalSec
	if intervalSec <= 0 {
		intervalSec = constant.DefaultIacSpecCleanupIntervalSec
	}
	return time.Now().Add(time.Duration(intervalSec) * time.Second), nil
}

// GetURL 返回供人工或外部触发的内部 POST 路由路径。
func (t *IacSpecCleanupTask) GetURL() string {
	return "/iac_spec/cleanup"
}

// Do 执行一轮 IaC Spec 残留清理，仅 master 节点执行实际清理操作，非 master 节点直接跳过。
func (t *IacSpecCleanupTask) Do(kt *kit.Kit) error {
	if t.sd == nil || !t.sd.IsMaster() {
		logs.Infof("current node is not master, skip iac spec cleanup, rid: %s", kt.Rid)
		return nil
	}

	logs.Infof("master node executing iac spec cleanup, rid: %s", kt.Rid)
	if err := spec.CleanExpiredAndFailedSpecs(kt, t.client); err != nil {
		logs.Errorf("iac spec cleanup task failed, err: %v, rid: %s", err, kt.Rid)
		return err
	}
	return nil
}
