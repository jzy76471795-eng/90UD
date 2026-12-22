package manager

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mySQLConnectionConfig struct {
	Address     string `json:"address"`
	Database    string `json:"database"`
	User        string `json:"user"`
	PasswordEnv string `json:"password_env"`
	TLSMode     string `json:"tls_mode"`
	TLSCAFile   string `json:"tls_ca_file,omitempty"`
	ServerUUID  string `json:"server_uuid,omitempty"`
	DumpBinary  string `json:"dump_binary,omitempty"`
}

func (config mySQLConnectionConfig) driverConfig() (*mysql.Config, error) {
	host, port, err := net.SplitHostPort(config.Address)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || strings.TrimSpace(host) == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
		return nil, errors.New("MySQL 需要明确的主机和端口")
	}
	if strings.TrimSpace(config.Database) == "" || strings.TrimSpace(config.User) == "" || config.PasswordEnv == "" {
		return nil, errors.New("MySQL 需要指定数据库、用户和密码环境变量名")
	}
	password, exists := os.LookupEnv(config.PasswordEnv)
	if !exists || (config.ServerUUID != "" && password == "") {
		return nil, errors.New("未设置指定的 MySQL 密码环境变量")
	}
	var tlsMode string
	switch config.TLSMode {
	case "required":
		tlsMode = "true"
	case "disabled":
		tlsMode = "false"
	default:
		return nil, errors.New("MySQL TLS 模式必须明确指定为 required 或 disabled")
	}
	driverConfig := mysql.NewConfig()
	driverConfig.Net = "tcp"
	driverConfig.Addr = config.Address
	driverConfig.DBName = config.Database
	driverConfig.User = config.User
	driverConfig.Passwd = password
	driverConfig.TLSConfig = tlsMode
	if config.TLSCAFile != "" {
		if config.TLSMode != "required" || !filepath.IsAbs(config.TLSCAFile) {
			return nil, errors.New("MySQL CA 文件必须是绝对路径，且必须启用 TLS")
		}
		pem, err := os.ReadFile(config.TLSCAFile)
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("MySQL CA 证书不可用")
		}
		driverConfig.TLSConfig = ""
		driverConfig.TLS = &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12}
	}
	driverConfig.Timeout = 5 * time.Second
	driverConfig.ReadTimeout = 15 * time.Second
	driverConfig.WriteTimeout = 15 * time.Second
	if err := driverConfig.Apply(mysql.Charset("utf8mb4", "")); err != nil {
		return nil, errors.New("MySQL 字符集配置无效")
	}
	return driverConfig, nil
}

// openMySQLDatabase serves explicitly selected MySQL connections, including
// the loopback rehearsal startup. The default service uses SQLite.
func openMySQLDatabase(ctx context.Context, config mySQLConnectionConfig) (*sql.DB, error) {
	driverConfig, err := config.driverConfig()
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(driverConfig)
	if err != nil {
		return nil, errors.New("无法创建 MySQL 连接器")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(3 * time.Minute)
	pingContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingContext); err != nil {
		_ = db.Close()
		if pingContext.Err() != nil {
			return nil, pingContext.Err()
		}
		return nil, errors.New("MySQL 连接验证失败")
	}
	return db, nil
}

// Match the Python BEGIN IMMEDIATE adapter by taking its shared write gate
// before reading or writing business rows in this MySQL transaction.
func mySQLWriteTransaction(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	store := stateStore{db: db}
	return store.transaction(ctx, func(tx *sql.Tx) error {
		var gateID int
		if err := tx.QueryRowContext(ctx, "SELECT lock_id FROM us90_write_gate WHERE lock_id=1 FOR UPDATE").Scan(&gateID); err != nil {
			return err
		}
		return fn(tx)
	})
}

func mysqlDuplicateKey(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1062
}
