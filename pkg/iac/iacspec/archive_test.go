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

package iacspec

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testArchiveEntry struct {
	name    string
	content string
	symlink bool
	isDir   bool
}

func buildZipBytes(t *testing.T, entries []testArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.symlink {
			hdr.SetMode(os.ModeSymlink | 0o777)
		} else if e.isDir {
			hdr.SetMode(os.ModeDir | 0o755)
		}
		w, err := zw.CreateHeader(hdr)
		require.NoError(t, err)
		if !e.isDir {
			_, err = w.Write([]byte(e.content))
			require.NoError(t, err)
		}
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func buildTarGzBytes(t *testing.T, entries []testArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644}
		switch {
		case e.symlink:
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = "/etc/passwd"
		case e.isDir:
			hdr.Typeflag = tar.TypeDir
			hdr.Mode = 0o755
		default:
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.content))
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if !e.isDir && !e.symlink {
			_, err := tw.Write([]byte(e.content))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func TestExtractFromArchiveZipAndTarGz(t *testing.T) {
	entries := []testArchiveEntry{
		{name: "my-repo/main.tf", content: `resource "a" "b" {}`},
		{name: "my-repo/modules/net/vpc.tf", content: `resource "vpc" "v" {}`},
		// 静默跳过项
		{name: "my-repo/terraform.tfvars", content: `env = "prod"`},
		{name: "my-repo/prod.tfvars.json", content: `{}`},
		{name: "my-repo/.git/config", content: `[core]`},
		{name: "my-repo/.terraform/providers/x.tf", content: `ignored`},
		{name: "__MACOSX/my-repo/._main.tf", content: `ignored`},
		{name: "my-repo/.DS_Store", content: `bin`},
		{name: "my-repo/unit.tftest.hcl", content: `run "a" {}`},
		{name: "my-repo/mock.tfmock.hcl", content: `mock_provider "a" {}`},
		{name: "my-repo/prod.tfbackend", content: `bucket = "x"`},
		{name: "my-repo/README.md", content: `# doc`},
		{name: "my-repo/terraform.tfstate.backup", content: `{}`},
		{name: "my-repo/prod.tfstate.123.backup", content: `{}`},
		{name: "my-repo/.terraform.tfstate.lock.info", content: `{}`},
	}

	expected := map[string]map[string]string{
		".":             {"main.tf": `resource "a" "b" {}`},
		"./modules/net": {"vpc.tf": `resource "vpc" "v" {}`},
	}

	zipData := buildZipBytes(t, entries)
	gotZip, err := ExtractFromArchive("project.zip", bytes.NewReader(zipData), ExtractOptions{})
	require.NoError(t, err)
	assert.Equal(t, expected, gotZip)

	tarGzData := buildTarGzBytes(t, entries)
	gotTar, err := ExtractFromArchive("project.tar.gz", bytes.NewReader(tarGzData), ExtractOptions{})
	require.NoError(t, err)
	assert.Equal(t, expected, gotTar)
}

func TestExtractFromArchiveRootLayout(t *testing.T) {
	t.Run("root already has tf files keeps original paths", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "main.tf", content: `locals { a = 1 }`},
			{name: "modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			".":             {"main.tf": `locals { a = 1 }`},
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}
		gotZip, err := ExtractFromArchive("flat.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotZip)

		gotTar, err := ExtractFromArchive("flat.tar.gz", bytes.NewReader(buildTarGzBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotTar)
	})

	t.Run("single wrapper dir with ignored top dirs still strips", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "__MACOSX/demo/._main.tf", content: "mac"},
			{name: ".git/HEAD", content: "ref: refs/heads/main"},
			{name: "demo/main.tf", content: `locals { a = 1 }`},
			{name: "demo/modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			".":             {"main.tf": `locals { a = 1 }`},
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}
		got, err := ExtractFromArchive("wrapped.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("root non-tf file prevents stripping subdirectory", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "README.md", content: "# missing root main.tf"},
			{name: "modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}
		gotZip, err := ExtractFromArchive("readme-root.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotZip)
		_, hasRoot := gotZip["."]
		assert.False(t, hasRoot)

		gotTar, err := ExtractFromArchive("readme-root.tar.gz", bytes.NewReader(buildTarGzBytes(t, entries)),
			ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotTar)
	})

	t.Run("sibling non-tf directory prevents stripping", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "docs/guide.md", content: "# doc"},
			{name: "modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}
		got, err := ExtractFromArchive("sibling-dir.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
		_, hasRoot := got["."]
		assert.False(t, hasRoot)
	})

	t.Run("sibling empty directory entry prevents stripping", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "extra/", isDir: true},
			{name: "demo/main.tf", content: `locals { a = 1 }`},
		}
		want := map[string]map[string]string{
			"./demo": {"main.tf": `locals { a = 1 }`},
		}
		got, err := ExtractFromArchive("sibling-empty.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("single wrapper dir without root tf strips only one level", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "demo/modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}
		got, err := ExtractFromArchive("nested.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
		_, hasRoot := got["."]
		assert.False(t, hasRoot)
	})

	t.Run("multiple top-level tf dirs keep original paths without stripping", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "other/main.tf", content: `locals { a = 1 }`},
			{name: "app/main.tf", content: `locals { b = 2 }`},
		}
		want := map[string]map[string]string{
			"./app":   {"main.tf": `locals { b = 2 }`},
			"./other": {"main.tf": `locals { a = 1 }`},
		}
		gotZip, err := ExtractFromArchive("multi.zip", bytes.NewReader(buildZipBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotZip)

		gotTar, err := ExtractFromArchive("multi.tar.gz", bytes.NewReader(buildTarGzBytes(t, entries)), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, gotTar)
	})

	t.Run("json normalize modules does not strip single top-level dir", func(t *testing.T) {
		got, err := NormalizeModules(map[string]map[string]string{
			"demo": {"main.tf": `locals { a = 1 }`},
		}, ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, map[string]map[string]string{
			"./demo": {"main.tf": `locals { a = 1 }`},
		}, got)
	})
}

func TestExtractFromArchiveRejectInvalidCases(t *testing.T) {
	longSeg := strings.Repeat("a", 257) + ".tf"
	cases := []struct {
		name    string
		entries []testArchiveEntry
		opt     ExtractOptions
		keyword string
	}{
		{
			name:    "reject tf.json",
			entries: []testArchiveEntry{{name: "main.tf.json", content: `{}`}},
			keyword: ".tf.json",
		},
		{
			name:    "reject override.tf",
			entries: []testArchiveEntry{{name: "override.tf", content: `locals {}`}},
			keyword: "override",
		},
		{
			name:    "reject suffix override.tf",
			entries: []testArchiveEntry{{name: "sub/net_override.tf", content: `locals {}`}},
			keyword: "override",
		},
		{
			name:    "reject symlink",
			entries: []testArchiveEntry{{name: "evil.tf", symlink: true}},
			keyword: "symlink",
		},
		{
			name:    "reject path traversal",
			entries: []testArchiveEntry{{name: "../evil.tf", content: `locals {}`}},
			keyword: "..",
		},
		{
			name:    "reject absolute path",
			entries: []testArchiveEntry{{name: "/etc/main.tf", content: `locals {}`}},
			keyword: "absolute",
		},
		{
			name:    "reject segment longer than 256",
			entries: []testArchiveEntry{{name: longSeg, content: `locals {}`}},
			keyword: "exceeds max length",
		},
		{
			name:    "reject single file exceeding limit",
			entries: []testArchiveEntry{{name: "big.tf", content: strings.Repeat("x", 100)}},
			opt:     ExtractOptions{MaxSingleFileBytes: 50, MaxArchiveBytes: 4096},
			keyword: "max single file",
		},
		{
			name:    "reject empty project after filtering",
			entries: []testArchiveEntry{{name: "README.md", content: "hello"}, {name: "a.tfvars", content: "x=1"}},
			keyword: "no valid .tf files",
		},
	}

	for _, tc := range cases {
		t.Run("zip/"+tc.name, func(t *testing.T) {
			data := buildZipBytes(t, tc.entries)
			_, err := ExtractFromArchive("test.zip", bytes.NewReader(data), tc.opt)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.keyword)
		})
		t.Run("tar.gz/"+tc.name, func(t *testing.T) {
			data := buildTarGzBytes(t, tc.entries)
			_, err := ExtractFromArchive("test.tar.gz", bytes.NewReader(data), tc.opt)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.keyword)
		})
	}

	t.Run("reject unsupported archive format", func(t *testing.T) {
		_, err := ExtractFromArchive("spec.rar", strings.NewReader("abc"), ExtractOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported archive format")
	})

	t.Run("reject archive exceeding maxArchiveBytes", func(t *testing.T) {
		data := buildZipBytes(t, []testArchiveEntry{{name: "main.tf", content: strings.Repeat("a", 512)}})
		_, err := ExtractFromArchive("spec.zip", bytes.NewReader(data), ExtractOptions{MaxArchiveBytes: 64})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds max")
	})
}

func TestExtractNormalizeModules(t *testing.T) {
	raw := map[string]map[string]string{
		".": {
			"main.tf":          `locals { a = 1 }`,
			"terraform.tfvars": `x = 1`,
		},
		"modules/net": {
			"vpc.tf": `resource "vpc" "a" {}`,
		},
	}
	got, err := NormalizeModules(raw, ExtractOptions{})
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]string{
		".":             {"main.tf": `locals { a = 1 }`},
		"./modules/net": {"vpc.tf": `resource "vpc" "a" {}`},
	}, got)

	_, err = NormalizeModules(map[string]map[string]string{
		"../bad": {"main.tf": `locals {}`},
	}, ExtractOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "..")

	_, err = NormalizeModules(map[string]map[string]string{
		".": {"override.tf": `locals {}`},
	}, ExtractOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "override")

	// JSON 模式 modules 内禁止传入任意 *.tfstate（须走顶层 tfstate 字段）。
	_, err = NormalizeModules(map[string]map[string]string{
		".": {
			"main.tf":           `locals {}`,
			"terraform.tfstate": `{"version":4,"resources":[]}`,
		},
	}, ExtractOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "top-level tfstate")
}

func TestExtractSpecFromArchiveWithTfstate(t *testing.T) {
	tfstateJSON := `{"version":4,"resources":[]}`

	t.Run("root terraform.tfstate extracted and aux files skipped", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "main.tf", content: `locals { a = 1 }`},
			{name: "terraform.tfstate", content: tfstateJSON},
			{name: "terraform.tfstate.backup", content: `old-backup`},
			{name: "terraform.tfstate.1700000000.backup", content: `ts-backup`},
			{name: ".terraform.tfstate.lock.info", content: `lock-info`},
		}
		for _, format := range []string{"zip", "tar.gz"} {
			var raw []byte
			if format == "zip" {
				raw = buildZipBytes(t, entries)
			} else {
				raw = buildTarGzBytes(t, entries)
			}
			res, err := ExtractSpecFromArchive("demo."+format, bytes.NewReader(raw), ExtractOptions{})
			require.NoError(t, err)
			assert.Equal(t, map[string]map[string]string{
				".": {"main.tf": `locals { a = 1 }`},
			}, res.Modules)
			assert.Equal(t, tfstateJSON, string(res.Tfstate))
		}
	})

	t.Run("single wrapper dir stripped before resolving root terraform.tfstate", func(t *testing.T) {
		entries := []testArchiveEntry{
			{name: "demo/main.tf", content: `locals { a = 1 }`},
			{name: "demo/terraform.tfstate", content: tfstateJSON},
			{name: "demo/modules/net/vpc.tf", content: `locals { b = 2 }`},
		}
		raw := buildTarGzBytes(t, entries)
		res, err := ExtractSpecFromArchive("demo.tar.gz", bytes.NewReader(raw), ExtractOptions{})
		require.NoError(t, err)
		assert.Equal(t, map[string]map[string]string{
			".":             {"main.tf": `locals { a = 1 }`},
			"./modules/net": {"vpc.tf": `locals { b = 2 }`},
		}, res.Modules)
		assert.Equal(t, tfstateJSON, string(res.Tfstate))
	})

	rejectCases := []struct {
		name    string
		entries []testArchiveEntry
		opt     ExtractOptions
		keyword string
	}{
		{
			name: "reject custom named tfstate",
			entries: []testArchiveEntry{
				{name: "main.tf", content: `locals {}`},
				{name: "prod.tfstate", content: tfstateJSON},
			},
			keyword: "custom named .tfstate",
		},
		{
			name: "reject subdirectory terraform.tfstate when root file exists",
			entries: []testArchiveEntry{
				{name: "main.tf", content: `locals {}`},
				{name: "sub/terraform.tfstate", content: tfstateJSON},
			},
			keyword: "subdirectory .tfstate",
		},
		{
			name: "reject deep subdirectory terraform.tfstate",
			entries: []testArchiveEntry{
				{name: "demo/main.tf", content: `locals {}`},
				{name: "demo/modules/net/terraform.tfstate", content: tfstateJSON},
			},
			keyword: "subdirectory .tfstate",
		},
		{
			name: "reject terraform.tfstate.d workspace state",
			entries: []testArchiveEntry{
				{name: "main.tf", content: `locals {}`},
				{name: "terraform.tfstate.d/dev/terraform.tfstate", content: tfstateJSON},
			},
			keyword: "subdirectory .tfstate",
		},
		{
			name: "reject tfstate exceeding MaxTfstateBytes",
			entries: []testArchiveEntry{
				{name: "main.tf", content: `locals {}`},
				{name: "terraform.tfstate", content: strings.Repeat("x", 128)},
			},
			opt:     ExtractOptions{MaxTfstateBytes: 64, MaxArchiveBytes: 4096},
			keyword: "max tfstate size",
		},
	}

	for _, tc := range rejectCases {
		t.Run("zip/"+tc.name, func(t *testing.T) {
			raw := buildZipBytes(t, tc.entries)
			_, err := ExtractSpecFromArchive("bad.zip", bytes.NewReader(raw), tc.opt)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.keyword)
		})
		t.Run("tar.gz/"+tc.name, func(t *testing.T) {
			raw := buildTarGzBytes(t, tc.entries)
			_, err := ExtractSpecFromArchive("bad.tar.gz", bytes.NewReader(raw), tc.opt)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.keyword)
		})
	}
}
