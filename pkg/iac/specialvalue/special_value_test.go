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

package specialvalue

import (
	"fmt"
	"sync"
	"testing"

	"hcm/pkg/criteria/constant"

	"github.com/stretchr/testify/assert"
)

func TestNewUnknownAndIsUnknown(t *testing.T) {
	u1 := NewUnknown()
	u2 := NewUnknown()
	assert.True(t, IsUnknown(u1))
	assert.True(t, IsUnknown(u2))

	u1["extra"] = "mutated"
	assert.False(t, IsUnknown(u1))
	assert.True(t, IsUnknown(u2))

	cases := []struct {
		name string
		val  any
		want bool
	}{
		{name: "valid unknown", val: map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown},
			want: true},
		{name: "nil", val: nil, want: false},
		{name: "empty map", val: map[string]any{}, want: false},
		{name: "string scalar", val: "unknown", want: false},
		{name: "wrong special value", val: map[string]any{constant.IaCSpecialValueKey: "foo"}, want: false},
		{name: "non-string special value", val: map[string]any{constant.IaCSpecialValueKey: 123}, want: false},
		{name: "extra field alongside special key",
			val: map[string]any{constant.IaCSpecialValueKey: "unknown", "env": "prod"}, want: false},
		{name: "string map type", val: map[string]string{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown},
			want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsUnknown(tc.val))
		})
	}
}

func TestContainsUnknown(t *testing.T) {
	cases := []struct {
		name string
		val  any
		want bool
	}{
		{name: "nil", val: nil, want: false},
		{name: "empty map", val: map[string]any{}, want: false},
		{name: "empty slice", val: []any{}, want: false},
		{name: "plain nested", val: map[string]any{"tags": map[string]any{"env": "prod"}, "ids": []any{"a"}},
			want: false},
		{name: "direct unknown", val: NewUnknown(), want: true},
		{name: "nested in map", val: map[string]any{"tags": map[string]any{"sg": NewUnknown()}}, want: true},
		{name: "nested in slice", val: map[string]any{"ids": []any{"sg-1", NewUnknown()}}, want: true},
		{name: "nested in map slice", val: []map[string]any{{"id": NewUnknown()}}, want: true},
		{name: "malformed special object not unknown", val: map[string]any{constant.IaCSpecialValueKey: "bad"},
			want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ContainsUnknown(tc.val))
		})
	}
}

func TestValidateSpecialValue_AllowUnknown(t *testing.T) {
	validNested := map[string]any{
		"sg_id": NewUnknown(),
		"tags":  map[string]any{"env": "prod", "sg": NewUnknown()},
		"ids":   []any{"sg-keep", NewUnknown()},
		"disks": []map[string]any{{"size": 50, "id": NewUnknown()}},
	}
	assert.NoError(t, ValidateSpecialValue("config", validNested, true))
	assert.NoError(t, ValidateSpecialValue("config", nil, true))
	assert.NoError(t, ValidateSpecialValue("config", map[string]any{}, true))

	invalidCases := []struct {
		name     string
		val      any
		wantPath string
	}{
		{
			name:     "unknown value string invalid in slice",
			val:      map[string]any{"tags": []any{map[string]any{constant.IaCSpecialValueKey: "foo"}}},
			wantPath: "config.tags[0]",
		},
		{
			name:     "extra key in special object",
			val:      map[string]any{"tags": map[string]any{constant.IaCSpecialValueKey: "unknown", "env": "prod"}},
			wantPath: "config.tags",
		},
		{
			name:     "non-string value in special object",
			val:      map[string]any{"a": map[string]any{constant.IaCSpecialValueKey: 123}},
			wantPath: "config.a",
		},
		{
			name:     "nil value in special object",
			val:      map[string]any{"a": map[string]any{constant.IaCSpecialValueKey: nil}},
			wantPath: "config.a",
		},
		{
			name:     "malformed string map",
			val:      map[string]any{"labels": map[string]string{constant.IaCSpecialValueKey: "bad"}},
			wantPath: "config.labels",
		},
		{
			name: "string map with unknown special value rejected",
			val: map[string]any{
				"labels": map[string]string{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown},
			},
			wantPath: "config.labels",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSpecialValue("config", tc.val, true)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantPath)
			assert.Contains(t, err.Error(), "invalid special value object")
		})
	}
	assert.NoError(t, ValidateSpecialValue("config", map[string]any{"labels": map[string]string{"env": "prod"}}, true))
}

func TestValidateSpecialValue_DisallowUnknown(t *testing.T) {
	clean := map[string]any{"id": "sg-1", "tags": map[string]any{"env": "prod"}}
	assert.NoError(t, ValidateSpecialValue("prior_state", clean, false))

	err := ValidateSpecialValue("prior_state", map[string]any{"nested": []any{NewUnknown()}}, false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "prior_state.nested[0]")

	err = ValidateSpecialValue("prior_state",
		map[string]any{"tags": map[string]string{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown}}, false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "prior_state.tags")
	assert.Contains(t, err.Error(), "invalid special value object")
}

func TestCollectUnknownPaths(t *testing.T) {
	assert.Nil(t, CollectUnknownPaths(nil))
	assert.Nil(t, CollectUnknownPaths(map[string]any{}))
	assert.Nil(t, CollectUnknownPaths(map[string]any{"id": "vpc-1", "tags": map[string]any{"env": "prod"}}))

	state := map[string]any{
		"instance_name":      NewUnknown(),
		"security_group_ids": []any{"sg-1", NewUnknown()},
		"tags":               map[string]any{"env": "prod", "sg": NewUnknown()},
		"disks":              []map[string]any{{"size": 50, "id": NewUnknown()}},
	}
	assert.Equal(t, []string{
		"disks[0].id",
		"instance_name",
		"security_group_ids[1]",
		"tags.sg",
	}, CollectUnknownPaths(state))
}

func TestSpecialValue_ConcurrentSafety(t *testing.T) {
	payload := buildNestedBenchmarkPayload()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				u := NewUnknown()
				assert.True(t, IsUnknown(u))
				assert.True(t, ContainsUnknown(payload))
				assert.NoError(t, ValidateSpecialValue("config", payload, true))
				assert.Error(t, ValidateSpecialValue("state", payload, false))
			}
		}()
	}
	wg.Wait()
}

func buildNestedBenchmarkPayload() map[string]any {
	root := make(map[string]any, 10)
	for i := 0; i < 10; i++ {
		lvl2 := make(map[string]any, 5)
		for j := 0; j < 5; j++ {
			lvl3 := map[string]any{
				"k1": fmt.Sprintf("val-%d-%d", i, j),
				"k2": map[string]any{
					"leaf_a": i*10 + j,
					"leaf_b": NewUnknown(),
				},
			}
			lvl2[fmt.Sprintf("sub_%d", j)] = lvl3
		}
		root[fmt.Sprintf("sec_%d", i)] = lvl2
	}
	return root
}

func BenchmarkSpecialValue(b *testing.B) {
	payload := buildNestedBenchmarkPayload()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidateSpecialValue("config", payload, true); err != nil {
			b.Fatal(err)
		}
		if !ContainsUnknown(payload) {
			b.Fatal("expected unknown")
		}
	}
}
