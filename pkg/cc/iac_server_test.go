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

package cc

import (
	"reflect"
	"strings"
	"testing"

	"hcm/pkg/criteria/constant"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestIacServerSettingTrySetDefaultAndValidate(t *testing.T) {
	raw := "network:\n  port: 9605\n"
	s := new(IacServerSetting)
	require.NoError(t, yaml.Unmarshal([]byte(raw), s))

	s.trySetDefault()
	require.NoError(t, s.Validate())

	assert.Equal(t, "127.0.0.1", s.Network.BindIP)
	assert.Equal(t, []string{"127.0.0.1:2379"}, s.Service.Etcd.Endpoints)
	assert.Equal(t, uint(200), s.Service.Etcd.DialTimeoutMS)
	assert.Equal(t, constant.DefaultIacSpecMaxArchiveBytes, s.IacSpec.MaxArchiveBytes)
	assert.Equal(t, constant.DefaultIacSpecMaxSingleFileBytes, s.IacSpec.MaxSingleFileBytes)
	assert.Equal(t, constant.DefaultIacSpecMaxTfstateBytes, s.IacSpec.MaxTfstateBytes)
	assert.Equal(t, constant.DefaultIacSpecMaxBatchBytes, s.IacSpec.MaxBatchBytes)
	assert.Equal(t, constant.DefaultIacSpecMaxBatchFiles, s.IacSpec.MaxBatchFiles)
	assert.Equal(t, constant.DefaultIacSpecUploadWriteTimeoutSec, s.IacSpec.UploadWriteTimeoutSec)
	assert.Equal(t, constant.DefaultIacSpecUploadingExpireSec, s.IacSpec.UploadingExpireSec)
	assert.Equal(t, constant.DefaultIacSpecCleanupIntervalSec, s.IacSpec.CleanupIntervalSec)
}

func TestIacServerSettingHasNoDatabaseField(t *testing.T) {
	tp := reflect.TypeOf(IacServerSetting{})
	for i := 0; i < tp.NumField(); i++ {
		assert.NotEqual(t, "Database", tp.Field(i).Name)
	}
}

func TestIacSpecConfigValidate(t *testing.T) {
	newValid := func() IacSpecConfig {
		cfg := IacSpecConfig{}
		cfg.trySetDefault()
		return cfg
	}

	assert.NoError(t, newValid().validate())

	cases := []struct {
		name    string
		modify  func(*IacSpecConfig)
		keyword string
	}{
		{"zero maxArchiveBytes", func(c *IacSpecConfig) { c.MaxArchiveBytes = 0 }, "maxArchiveBytes"},
		{"negative maxArchiveBytes", func(c *IacSpecConfig) { c.MaxArchiveBytes = -1 }, "maxArchiveBytes"},
		{"zero maxSingleFileBytes", func(c *IacSpecConfig) { c.MaxSingleFileBytes = 0 }, "maxSingleFileBytes"},
		{"single file exceeds archive", func(c *IacSpecConfig) { c.MaxSingleFileBytes = c.MaxArchiveBytes + 1 },
			"maxSingleFileBytes"},
		{"zero maxTfstateBytes", func(c *IacSpecConfig) { c.MaxTfstateBytes = 0 }, "maxTfstateBytes"},
		{"negative maxTfstateBytes", func(c *IacSpecConfig) { c.MaxTfstateBytes = -1 }, "maxTfstateBytes"},
		{"tfstate exceeds archive", func(c *IacSpecConfig) { c.MaxTfstateBytes = c.MaxArchiveBytes + 1 },
			"maxTfstateBytes"},
		{"zero maxBatchBytes", func(c *IacSpecConfig) { c.MaxBatchBytes = 0 }, "maxBatchBytes"},
		{"zero maxBatchFiles", func(c *IacSpecConfig) { c.MaxBatchFiles = 0 }, "maxBatchFiles"},
		{"maxBatchFiles exceeds limit", func(c *IacSpecConfig) {
			c.MaxBatchFiles = constant.BatchOperationMaxLimit + 1
		}, "maxBatchFiles"},
		{"zero uploadWriteTimeoutSec", func(c *IacSpecConfig) { c.UploadWriteTimeoutSec = 0 },
			"uploadWriteTimeoutSec"},
		{"zero uploadingExpireSec", func(c *IacSpecConfig) { c.UploadingExpireSec = 0 }, "uploadingExpireSec"},
		{"uploadWriteTimeoutSec equals uploadingExpireSec", func(c *IacSpecConfig) {
			c.UploadWriteTimeoutSec = 45
			c.UploadingExpireSec = 45
		}, "uploadWriteTimeoutSec"},
		{"uploadWriteTimeoutSec greater than uploadingExpireSec", func(c *IacSpecConfig) {
			c.UploadWriteTimeoutSec = 60
			c.UploadingExpireSec = 45
		}, "uploadWriteTimeoutSec"},
		{"zero cleanupIntervalSec", func(c *IacSpecConfig) { c.CleanupIntervalSec = 0 }, "cleanupIntervalSec"},
		{"negative cleanupIntervalSec", func(c *IacSpecConfig) { c.CleanupIntervalSec = -10 }, "cleanupIntervalSec"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newValid()
			tc.modify(&cfg)
			err := cfg.validate()
			require.Error(t, err)
			assert.True(t, strings.Contains(err.Error(), tc.keyword),
				"error %q should contain %q", err.Error(), tc.keyword)
		})
	}
}
