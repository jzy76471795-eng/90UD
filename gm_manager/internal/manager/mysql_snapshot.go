package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const maxMySQLSnapshotSize = 512 << 20

type snapshotSizeLimit struct {
	writer io.Writer
	size   int64
}

func (limit *snapshotSizeLimit) Write(raw []byte) (int, error) {
	if limit.size+int64(len(raw)) > maxMySQLSnapshotSize {
		return 0, errors.New("MySQL snapshot limit exceeded")
	}
	size, err := limit.writer.Write(raw)
	limit.size += int64(size)
	return size, err
}

func (s *Service) downloadMySQLSnapshot(w http.ResponseWriter, r *http.Request) {
	backup, checksum, size, err := s.mysqlSnapshot(r.Context())
	if err != nil {
		writeError(w, err, "")
		return
	}
	defer os.Remove(backup.Name())
	defer backup.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Minute))
	w.Header().Set("Content-Type", "application/sql")
	w.Header().Set("Content-Disposition", `attachment; filename="players.mysql.sql"`)
	w.Header().Set("X-Backup-Format", "mysql-sql")
	w.Header().Set("X-Content-SHA256", checksum)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, backup)
}

func (s *Service) mysqlSnapshot(parent context.Context) (backup *os.File, checksum string, size int64, err error) {
	config := s.config.mysqlConnection()
	binary := config.DumpBinary
	base := filepath.Base(binary)
	if !filepath.IsAbs(binary) || !strings.EqualFold(base, "mysqldump.exe") && base != "mysqldump" {
		return nil, "", 0, fail(503, "mysql_backup_unconfigured", "尚未配置 mysqldump 的绝对路径")
	}
	info, err := os.Lstat(binary)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", 0, fail(503, "mysql_backup_unconfigured", "隔离 MySQL 备份程序不可读取")
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	var nonTransactional int
	if err = s.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' AND (ENGINE IS NULL OR ENGINE<>'InnoDB')`).Scan(&nonTransactional); err != nil || nonTransactional > 0 {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "含有非 InnoDB 表或无法确认 MySQL 表结构")
	}
	host, port, err := net.SplitHostPort(config.Address)
	if err != nil || s.config.MySQLRehearsal != nil && !rehearsalLoopbackAddress(config.Address) {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "MySQL 备份地址不可用")
	}
	password, exists := os.LookupEnv(config.PasswordEnv)
	if !exists {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "未配置隔离 MySQL 备份密码")
	}
	tlsMode := "REQUIRED"
	if config.TLSMode == "disabled" {
		tlsMode = "DISABLED"
	}
	args := []string{"--no-defaults", "--protocol=TCP", "--host=" + host, "--port=" + port, "--user=" + config.User}
	if s.config.MySQL != nil || config.TLSCAFile != "" {
		tlsMode = "VERIFY_IDENTITY"
		args = append(args, "--ssl-ca="+config.TLSCAFile)
	}
	args = append(args, "--ssl-mode="+tlsMode, "--default-character-set=utf8mb4", "--single-transaction",
		"--quick", "--no-tablespaces", "--set-gtid-purged=OFF", "--skip-lock-tables", "--skip-add-drop-table",
		"--hex-blob", "--routines", "--events", "--triggers", "--", config.Database)
	cmd := exec.CommandContext(ctx, binary, args...)
	configureSnapshotProcess(cmd)
	env := cmd.Environ()
	cmd.Env = make([]string, 0, len(env)+1)
	for _, value := range env {
		name, _, _ := strings.Cut(value, "=")
		if !strings.EqualFold(name, "MYSQL_PWD") && !strings.EqualFold(name, config.PasswordEnv) {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+password)
	f, err := os.CreateTemp(s.config.DataDirectory, ".mysql-snapshot-*.sql")
	if err != nil {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "无法为隔离 MySQL 创建临时备份")
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	hash := sha256.New()
	limit := &snapshotSizeLimit{writer: io.MultiWriter(f, hash)}
	cmd.Stdout = limit
	if err = cmd.Run(); err != nil || limit.size == 0 {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "隔离 MySQL 一致备份未完成")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, "", 0, fail(503, "mysql_backup_unavailable", "隔离 MySQL 临时备份无法回读")
	}
	ok = true
	return f, hex.EncodeToString(hash.Sum(nil)), limit.size, nil
}
