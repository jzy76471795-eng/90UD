//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"newadmin/internal/adminapi"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

var (
	winRMComputerName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,63}$`)
	winRMFileAddress  = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
)

func winRMCredentialPath(selection string) (string, error) {
	if selection = strings.TrimSpace(selection); selection == "" {
		selection = strings.TrimSpace(os.Getenv("USDOF_GM_WINRM_CREDENTIALS"))
	}
	if selection == "" {
		return "", fmt.Errorf("请选择已有 WinRM 凭据文件。更新使用文件内的主机、账号和密码")
	}
	path, err := filepath.Abs(selection)
	if err != nil {
		return "", fmt.Errorf("WinRM 凭据文件路径无效")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("WinRM 凭据文件不可读，请选择已有文件")
	}
	return path, nil
}

func checkWinRMCredentialTarget(path, hostname string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("WinRM 凭据文件不可读")
	}
	defer file.Close()
	reader := bufio.NewReader(io.LimitReader(file, 4096))
	line, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("WinRM 凭据文件缺少主机行")
	}
	if address := winRMFileAddress.FindString(line); address == "" || address != hostname {
		return fmt.Errorf("凭据文件中的 WinRM 地址与已连接的 HTTPS 管理地址不一致")
	}
	return nil
}

func stageWinRMCandidate(source, directory, expectedSHA string) (string, error) {
	input, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer input.Close()
	const maxCandidateSize = 64 * 1024 * 1024
	staged, err := os.CreateTemp(directory, "gm-candidate-*.exe")
	if err != nil {
		return "", err
	}
	path := staged.Name()
	size, err := io.Copy(staged, io.LimitReader(input, maxCandidateSize+1))
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil && (size < 64 || size > maxCandidateSize) {
		err = fmt.Errorf("候选 GM 程序大小不符")
	}
	if err == nil {
		var sha string
		sha, err = sha256File(path)
		if err == nil && sha != expectedSHA {
			err = fmt.Errorf("候选 GM 程序在校验后发生变化")
		}
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func deployUsingWinRM(ctx context.Context, c *adminapi.Client, source, newSHA, id, credentials string, backup managerBackup, reserve func() error, out *adminapi.Receipt) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	base := filepath.Dir(exe)
	python := filepath.Join(base, "运维运行时", "python", "python.exe")
	helper := filepath.Join(base, "运维工具", "gm_deploy.py")
	if _, err = os.Stat(python); err != nil {
		return fmt.Errorf("缺少本机运维运行时，请使用完整交付目录")
	}
	if _, err = os.Stat(helper); err != nil {
		return fmt.Errorf("缺少本机加密WinRM运维工具")
	}
	target, err := url.Parse(c.Endpoint())
	if err != nil || target.Scheme != "https" || target.Hostname() == "" {
		return fmt.Errorf("WinRM 更新需要已验证的 HTTPS 管理服务")
	}
	if err = checkWinRMCredentialTarget(credentials, target.Hostname()); err != nil {
		return err
	}
	var status adminapi.Status
	if err = c.Do(ctx, "GET", "/manage/v1/status", "", nil, &status); err != nil {
		return err
	}
	computer := strings.TrimSpace(status.Hostname)
	if !winRMComputerName.MatchString(computer) {
		return fmt.Errorf("已连接的管理服务未提供有效 Windows 主机名")
	}
	if expected := strings.TrimSpace(os.Getenv("USDOF_GM_WINRM_COMPUTER_NAME")); expected != "" && !strings.EqualFold(expected, computer) {
		return fmt.Errorf("显式配置的 WinRM 主机名与已连接的管理服务不一致")
	}
	staged, err := stageWinRMCandidate(source, backup.Directory, newSHA)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	raw, err := json.Marshal(map[string]string{
		"candidate": staged, "backup": backup.Directory, "host": target.Hostname(), "id": id,
		"old_sha256": backup.BinarySHA, "new_sha256": newSHA, "config_sha256": backup.ConfigSHA,
		"database_sha256": backup.DatabaseSHA, "database_file": backup.DatabaseFile, "database_format": backup.DatabaseFormat,
	})
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, python, "-B", "-X", "utf8", helper)
	command.Dir = base
	command.Stdin = bytes.NewReader(raw)
	command.Stderr = nil
	command.Env = append(os.Environ(),
		"PYTHONDONTWRITEBYTECODE=1", "TEMP="+filepath.Join(localDataDirectory(), "tmp"), "TMP="+filepath.Join(localDataDirectory(), "tmp"),
		"USDOF_GM_DEPLOY_ROOT="+backup.Directory, "USDOF_GM_WINRM_CREDENTIALS="+credentials,
		"USDOF_GM_WINRM_COMPUTER_NAME="+strings.ToUpper(computer),
	)
	_ = os.MkdirAll(filepath.Join(localDataDirectory(), "tmp"), 0700)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err = reserve(); err != nil {
		return err
	}
	response, runErr := command.Output()
	var reply struct {
		OK      bool             `json:"ok"`
		Receipt adminapi.Receipt `json:"receipt"`
		Error   string           `json:"error"`
	}
	if json.Unmarshal(response, &reply) != nil || runErr != nil || !reply.OK ||
		reply.Receipt.RequestID != id || reply.Receipt.Action != "manager.deploy" || reply.Receipt.State != "confirmed" {
		return fmt.Errorf("加密WinRM部署未完成，请查询原部署回执（%s）", id)
	}
	*out = reply.Receipt
	out.Message = "GM程序部署完成；TLS和实际进程已核对，游戏服务未重启。"
	return nil
}
