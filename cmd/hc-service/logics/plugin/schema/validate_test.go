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

package schema

import (
	"strings"
	"testing"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/specialvalue"

	"github.com/zclconf/go-cty/cty"
)

type ctyValidateCase struct {
	name          string
	ty            cty.Type
	val           any
	wantErrSubstr string
}

func runCtyValidateCases(t *testing.T, allowUnknown bool, cases []ctyValidateCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCtyType(tc.ty, tc.val, "field", allowUnknown)
			if tc.wantErrSubstr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErrSubstr)
			}
			if errf.Error(err).Code != errf.InvalidParameter {
				t.Fatalf("expected InvalidParameter code, got %d (%v)", errf.Error(err).Code, err)
			}
			if !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErrSubstr, err)
			}
		})
	}
}

func TestValidateCtyType_DisallowUnknownAndMalformedSpecial(t *testing.T) {
	unk := specialvalue.NewUnknown()
	bad := map[string]any{constant.IaCSpecialValueKey: "bad"}
	extra := map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown, "extra": "v"}
	objWithReserved := cty.Object(map[string]cty.Type{constant.IaCSpecialValueKey: cty.String})

	cases := []ctyValidateCase{
		// cty.Map(cty.String)
		{name: "map(string) valid", ty: cty.Map(cty.String), val: map[string]any{"env": "prod"}},
		{name: "map(string) reject unknown", ty: cty.Map(cty.String), val: unk,
			wantErrSubstr: "must not contain unknown"},
		{name: "map(string) reject bad", ty: cty.Map(cty.String), val: bad, wantErrSubstr: "invalid special value"},
		{name: "map(string) reject extra key", ty: cty.Map(cty.String), val: extra,
			wantErrSubstr: "invalid special value"},
		// cty.DynamicPseudoType
		{name: "dynamic valid map", ty: cty.DynamicPseudoType, val: map[string]any{"env": "prod"}},
		{name: "dynamic reject unknown", ty: cty.DynamicPseudoType, val: unk,
			wantErrSubstr: "must not contain unknown"},
		{name: "dynamic reject bad", ty: cty.DynamicPseudoType, val: bad, wantErrSubstr: "invalid special value"},
		{name: "dynamic reject extra key", ty: cty.DynamicPseudoType, val: extra,
			wantErrSubstr: "invalid special value"},
		// cty.NilType
		{name: "niltype valid list", ty: cty.NilType, val: []any{"a", "b"}},
		{name: "niltype reject unknown", ty: cty.NilType, val: unk, wantErrSubstr: "must not contain unknown"},
		{name: "niltype reject bad", ty: cty.NilType, val: bad, wantErrSubstr: "invalid special value"},
		{name: "niltype reject extra key", ty: cty.NilType, val: extra, wantErrSubstr: "invalid special value"},
		// cty.List(cty.DynamicPseudoType)
		{name: "list(dynamic) valid", ty: cty.List(cty.DynamicPseudoType), val: []any{"a", map[string]any{"k": "v"}}},
		{name: "list(dynamic) reject unknown elem", ty: cty.List(cty.DynamicPseudoType), val: []any{unk},
			wantErrSubstr: "must not contain unknown"},
		{name: "list(dynamic) reject bad elem", ty: cty.List(cty.DynamicPseudoType), val: []any{bad},
			wantErrSubstr: "invalid special value"},
		{name: "list(dynamic) reject extra elem", ty: cty.List(cty.DynamicPseudoType), val: []any{extra},
			wantErrSubstr: "invalid special value"},
		// cty.Map(cty.DynamicPseudoType)
		{name: "map(dynamic) valid", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": []any{1, "v"}}},
		{name: "map(dynamic) reject top unknown", ty: cty.Map(cty.DynamicPseudoType), val: unk,
			wantErrSubstr: "must not contain unknown"},
		{name: "map(dynamic) reject elem unknown", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": unk},
			wantErrSubstr: "must not contain unknown"},
		{name: "map(dynamic) reject top bad", ty: cty.Map(cty.DynamicPseudoType), val: bad,
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject elem bad", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": bad},
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject top extra", ty: cty.Map(cty.DynamicPseudoType), val: extra,
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject elem extra", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": extra},
			wantErrSubstr: "invalid special value"},
		// cty.Object with reserved key attribute
		{name: "object(reserved) reject unknown", ty: objWithReserved, val: unk,
			wantErrSubstr: "must not contain unknown"},
		{name: "object(reserved) reject bad", ty: objWithReserved, val: bad, wantErrSubstr: "invalid special value"},
	}

	runCtyValidateCases(t, false, cases)
}

func TestValidateCtyType_AllowUnknownAndRejectMalformed(t *testing.T) {
	unk := specialvalue.NewUnknown()
	bad := map[string]any{constant.IaCSpecialValueKey: "bad"}
	extra := map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown, "env": "prod"}
	objWithReserved := cty.Object(map[string]cty.Type{constant.IaCSpecialValueKey: cty.String})

	cases := []ctyValidateCase{
		// cty.Map(cty.String)
		{name: "map(string) allow top unknown", ty: cty.Map(cty.String), val: unk},
		{name: "map(string) allow elem unknown", ty: cty.Map(cty.String), val: map[string]any{"env": "prod", "k": unk}},
		{name: "map(string) reject bad", ty: cty.Map(cty.String), val: bad, wantErrSubstr: "invalid special value"},
		{name: "map(string) reject extra key", ty: cty.Map(cty.String), val: extra,
			wantErrSubstr: "invalid special value"},
		// cty.DynamicPseudoType
		{name: "dynamic allow top unknown", ty: cty.DynamicPseudoType, val: unk},
		{name: "dynamic allow nested unknown", ty: cty.DynamicPseudoType, val: map[string]any{"k": []any{unk}}},
		{name: "dynamic reject bad", ty: cty.DynamicPseudoType, val: bad, wantErrSubstr: "invalid special value"},
		{name: "dynamic reject extra key", ty: cty.DynamicPseudoType, val: extra,
			wantErrSubstr: "invalid special value"},
		// cty.NilType
		{name: "niltype allow top unknown", ty: cty.NilType, val: unk},
		{name: "niltype allow nested unknown", ty: cty.NilType, val: map[string]any{"k": unk}},
		{name: "niltype reject bad", ty: cty.NilType, val: bad, wantErrSubstr: "invalid special value"},
		{name: "niltype reject extra key", ty: cty.NilType, val: extra, wantErrSubstr: "invalid special value"},
		// cty.List(cty.DynamicPseudoType)
		{name: "list(dynamic) allow top unknown", ty: cty.List(cty.DynamicPseudoType), val: unk},
		{name: "list(dynamic) allow elem unknown", ty: cty.List(cty.DynamicPseudoType), val: []any{"a", unk}},
		{name: "list(dynamic) reject bad elem", ty: cty.List(cty.DynamicPseudoType), val: []any{bad},
			wantErrSubstr: "invalid special value"},
		{name: "list(dynamic) reject extra elem", ty: cty.List(cty.DynamicPseudoType), val: []any{extra},
			wantErrSubstr: "invalid special value"},
		// cty.Map(cty.DynamicPseudoType)
		{name: "map(dynamic) allow top unknown", ty: cty.Map(cty.DynamicPseudoType), val: unk},
		{name: "map(dynamic) allow elem unknown", ty: cty.Map(cty.DynamicPseudoType),
			val: map[string]any{"env": "prod", "k": unk}},
		{name: "map(dynamic) reject top bad", ty: cty.Map(cty.DynamicPseudoType), val: bad,
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject top extra", ty: cty.Map(cty.DynamicPseudoType), val: extra,
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject elem bad", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": bad},
			wantErrSubstr: "invalid special value"},
		{name: "map(dynamic) reject elem extra", ty: cty.Map(cty.DynamicPseudoType), val: map[string]any{"k": extra},
			wantErrSubstr: "invalid special value"},
		// cty.Object with reserved key attribute
		{name: "object(reserved) allow top unknown", ty: objWithReserved, val: unk},
		{name: "object(reserved) reject bad", ty: objWithReserved, val: bad, wantErrSubstr: "invalid special value"},
		{name: "object(reserved) reject extra", ty: objWithReserved, val: extra,
			wantErrSubstr: "invalid special value"},
	}

	runCtyValidateCases(t, true, cases)
}
