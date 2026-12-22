//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"newadmin/internal/clientrelease"
)

func fixtureReleaseEnvelope(t *testing.T, npkSHA string) clientrelease.Envelope {
	t.Helper()
	pvf := strings.Repeat("a", 64)
	fixed := strings.Repeat("b", 64)
	target := clientrelease.Target{
		Schema: 3, Version: "r-test", PVF: pvf, Exe: fixed,
		Files: []clientrelease.File{
			{Path: "Script.pvf", Size: 900, SHA: pvf},
			{Path: clientrelease.Launcher, Size: 700, SHA: fixed},
			{Path: clientrelease.Assist, Size: 120, SHA: fixed},
			{Path: clientrelease.Tooltip, Size: 140, SHA: fixed},
			{Path: "ImagePacks2/test.npk", Size: 230, SHA: npkSHA},
		},
		Members: []string{"ImagePacks2/test.npk"},
	}
	raw, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	return clientrelease.Envelope{Payload: base64.StdEncoding.EncodeToString(raw)}
}

func TestClientReleaseResultShowsActualCheckAndChangedFiles(t *testing.T) {
	update := clientrelease.Record{
		ID: "draft", Title: "示例发布", State: "imported", Created: "2026-12-16 11:30:00",
		Package: clientrelease.Package{
			URL: "https://example.test/update.zip", Size: 2048, SHA: strings.Repeat("e", 64),
			Envelope: fixtureReleaseEnvelope(t, strings.Repeat("d", 64)),
		},
	}
	imported, err := describeClientRelease(update, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"当前状态：已导入", "下一步：保存直链", "尚未从直链下载", "2048 字节", "ZIP SHA-256：", "ZIP 内  ImagePacks2/test.npk"} {
		if !strings.Contains(imported, value) {
			t.Errorf("initial import is missing %q", value)
		}
	}
	if strings.Contains(imported, "公网下载通过") || strings.Contains(imported, "新增  Script.pvf") {
		t.Error("import output treats an unverified ZIP as checked or an unknown prior state as a change")
	}

	baseline := update
	baseline.ID, baseline.Title = "prior", "上一份正式发布"
	baseline.Package.Envelope = fixtureReleaseEnvelope(t, strings.Repeat("c", 64))
	update.Checked, update.Trial, update.Published, update.Paused = "11:31", "11:32", "11:33", "11:34"
	update.State = "paused"
	result, err := describeClientRelease(update, &baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		"当前状态：已暂停", "公网下载通过", "隔离生效时间：11:32", "正式生效时间：11:33", "暂停时间：11:34",
		"对照：上一份正式发布", "更新  ImagePacks2/test.npk", "同摘要文件：4 项",
	} {
		if !strings.Contains(result, value) {
			t.Errorf("release output is missing %q", value)
		}
	}
	if strings.Contains(result, "更新  Script.pvf") || strings.Contains(result, "版本：31") {
		t.Error("result incorrectly marks an unchanged PVF or displays the legacy configuration revision")
	}
}
