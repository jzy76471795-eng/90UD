//go:build windows

package manager

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func (s *Service) runSystem(ctx context.Context, command string) error {
	args := []string{"/a"}
	if command == "reboot" {
		args = []string{"/r", "/t", "30", "/d", "p:4:1", "/c", "90US GM requested restart"}
	} else if command != "cancel_reboot" {
		return fail(400, "invalid_system_command", "系统命令无效")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "shutdown.exe"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if cmd.Run() != nil {
		return fail(502, "system_command_failed", "Windows没有确认重启/取消命令，请核对系统状态和权限")
	}
	return nil
}

func (s *Service) verifySystemRebootReadiness(ctx context.Context) error {
	root := filepath.Clean(s.config.ServerRoot)
	script := `$ErrorActionPreference='Stop'
$root=` + psLiteral(root) + `
$dbName=` + psLiteral(s.config.SystemRebootDBService) + `
$gameTask=` + psLiteral(s.config.GameTaskName) + `
$gmTask=` + psLiteral(s.config.ManagerTaskName) + `
$db=@(Get-CimInstance Win32_Service | Where-Object {$_.Name -eq $dbName})
if($db.Count -ne 1 -or $db[0].StartMode -ne 'Auto' -or $db[0].State -ne 'Running'){throw 'MySQL automatic service unavailable'}
$cmd=Join-Path $env:SystemRoot 'System32\cmd.exe'
foreach($item in @(@{Name=$gameTask;Entry=(Join-Path $root '启动公网服务端.cmd');Cwd=$root},@{Name=$gmTask;Entry=(Join-Path $root '.mysql-active-runtime\gm-task.cmd');Cwd=(Join-Path $root 'gm_manager')})){
 $task=Get-ScheduledTask -TaskName $item.Name -TaskPath '\'
 $boot=@($task.Triggers | Where-Object {$_.CimClass.CimClassName -eq 'MSFT_TaskBootTrigger' -and $_.Enabled})
 if(-not $task.Settings.Enabled -or $boot.Count -lt 1 -or @($task.Actions).Count -ne 1 -or $task.Principal.UserId -notin @('SYSTEM','S-1-5-18','NT AUTHORITY\SYSTEM')){throw 'Startup task unavailable'}
 $action=$task.Actions[0]
 $expected='/d /s /c ""'+$item.Entry+'""'
 if($action.Execute -ine $cmd -or $action.Arguments -ine $expected -or $action.WorkingDirectory -ine $item.Cwd -or -not(Test-Path -LiteralPath $item.Entry -PathType Leaf)){throw 'Unexpected startup task entry'}
}
`
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	path := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(deadline, path, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Run(); err != nil {
		return fail(409, "reboot_startup_not_ready", "未确认 MySQL、游戏及 GM 的开机启动任务，未安排系统重启")
	}
	return nil
}
