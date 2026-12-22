package manager

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func validateMySQLJobMigration(ctx context.Context, db *sql.DB) error {
	for _, section := range []string{"registrationBonus", "welfare"} {
		value, err := getGameConfig(ctx, db, section)
		if err != nil || value["enabled"] == true {
			return fmt.Errorf("隔离 MySQL 未确认旧的 %s 规则已迁移", section)
		}
	}
	for _, query := range []string{
		"SELECT COUNT(*) FROM gmkit_first_role_rewards WHERE claimed_at IS NULL",
		"SELECT COUNT(*) FROM gmkit_schedules WHERE JSON_UNQUOTE(JSON_EXTRACT(document,'$.enabled')) IN ('true','1')",
		"SELECT COUNT(*) FROM gmkit_announcement_schedule WHERE JSON_UNQUOTE(JSON_EXTRACT(document,'$.enabled')) IN ('true','1')",
	} {
		var pending int
		if err := db.QueryRowContext(ctx, query).Scan(&pending); err != nil || pending > 0 {
			return fmt.Errorf("隔离 MySQL 的旧发奖和定时计划需要先核对")
		}
	}
	return nil
}

func rehearsalLoopbackAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	number, err := strconv.Atoi(port)
	return ip != nil && ip.IsLoopback() && err == nil && number > 0 && number <= 65535
}

func (config Config) validateMySQLRehearsal() error {
	if !config.DirectDatabase || config.GameDatabase != "" ||
		config.AllowSystemReboot || config.ManagerTaskName != "" || config.GameTaskName != "" ||
		config.ManagerDirectory != "" || config.ServerRoot != "" {
		return fmt.Errorf("隔离 MySQL 要求数据库直连，并且不能启用 SQLite 文件或运行目录操作")
	}
	if !rehearsalLoopbackAddress(config.Listen) || !rehearsalLoopbackAddress(config.LauncherListen) ||
		!rehearsalLoopbackAddress(config.MySQLRehearsal.Address) || config.Listen == config.LauncherListen {
		return fmt.Errorf("隔离 MySQL 和两个不同的网关监听地址必须使用显式环回端口")
	}
	if ip := net.ParseIP(config.LauncherPublicHost); ip == nil || ip.To4() == nil || !ip.IsLoopback() {
		return fmt.Errorf("隔离登录器地址必须使用 IPv4 环回")
	}
	if config.TLSCertificate == "" || config.TLSKey == "" || config.LauncherCertificate == "" || config.LauncherKey == "" ||
		!filepath.IsAbs(config.ControlEndpointFile) {
		return fmt.Errorf("隔离 MySQL 要求双端 HTTPS 证书和绝对游戏控制端点文件")
	}
	suffix, found := strings.CutPrefix(config.MySQLRehearsal.Database, "us90_rehearsal_go_process_")
	if !found || !launcherHex(suffix, 8) {
		return fmt.Errorf("隔离 MySQL 只接受专用进程演练数据库")
	}
	return nil
}

func (config Config) mysqlConnection() *mySQLConnectionConfig {
	if config.MySQL != nil {
		return config.MySQL
	}
	return config.MySQLRehearsal
}

func (config Config) usesMySQL() bool { return config.mysqlConnection() != nil }

var mysqlUUIDPattern = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var rebootServiceName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (config Config) validateMySQL() error {
	if config.MySQL == nil {
		return config.validateMySQLRehearsal()
	}
	if config.MySQLRehearsal != nil {
		return fmt.Errorf("mysql 与 mysql_rehearsal 不能同时启用")
	}
	if !config.DirectDatabase || config.GameDatabase != "" {
		return fmt.Errorf("正式 MySQL 要求数据库直连并禁用 SQLite")
	}
	if config.AllowSystemReboot {
		if !rebootServiceName.MatchString(config.SystemRebootDBService) || config.GameTaskName == "" || config.ManagerTaskName == "" {
			return fmt.Errorf("正式 MySQL 系统重启需要指定 MySQL 服务、游戏和管理开机任务")
		}
		host, _, err := net.SplitHostPort(config.MySQL.Address)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("正式 MySQL 系统重启需要本机数据库服务")
		}
	}
	if config.MySQL.TLSMode != "required" || !filepath.IsAbs(config.MySQL.TLSCAFile) || !mysqlUUIDPattern.MatchString(config.MySQL.ServerUUID) {
		return fmt.Errorf("正式 MySQL 要求 CA 校验、TLS 和预期 server_uuid")
	}
	if strings.HasPrefix(strings.ToLower(config.MySQL.Database), "us90_rehearsal_") {
		return fmt.Errorf("正式 MySQL 配置不能连接演练数据库")
	}
	if !filepath.IsAbs(config.ServerRoot) || !filepath.IsAbs(config.ControlEndpointFile) ||
		(config.ManagerDirectory != "" && !filepath.IsAbs(config.ManagerDirectory)) {
		return fmt.Errorf("正式 MySQL 要求绝对游戏目录及控制端点文件")
	}
	if !explicitListener(config.Listen) || !explicitListener(config.LauncherListen) || config.Listen == config.LauncherListen {
		return fmt.Errorf("正式 MySQL 要求两个不同的明确监听地址")
	}
	if ip := net.ParseIP(config.LauncherPublicHost); ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("正式 MySQL 要求明确的登录器 IPv4 地址")
	}
	for _, path := range []string{config.TLSCertificate, config.TLSKey, config.LauncherCertificate, config.LauncherKey} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("正式 MySQL 要求双端 HTTPS 证书与私钥绝对路径")
		}
	}
	if config.GameTaskName != "" {
		if strings.TrimSpace(config.GameTaskName) != config.GameTaskName || strings.ContainsAny(config.GameTaskName, "\\/*?[]\r\n\x00") ||
			strings.ContainsAny(config.ServerRoot, "%!^\"\r\n") || len(config.ServicePorts) == 0 {
			return fmt.Errorf("正式 MySQL 启停要求固定任务名称及明确的探测端口")
		}
		_, gmPort, _ := net.SplitHostPort(config.Listen)
		_, launcherPort, _ := net.SplitHostPort(config.LauncherListen)
		gmPortNumber, _ := strconv.Atoi(gmPort)
		launcherPortNumber, _ := strconv.Atoi(launcherPort)
		ports := make(map[int]bool, len(config.ServicePorts))
		for _, port := range config.ServicePorts {
			if !strings.EqualFold(port.Protocol, "tcp") || port.Port <= 0 || port.Port > 65535 || port.Port == 17890 ||
				port.Port == gmPortNumber || port.Port == launcherPortNumber || ports[port.Port] {
				return fmt.Errorf("正式 MySQL 启停探测端口无效或重复")
			}
			ports[port.Port] = true
		}
	}
	return nil
}

func explicitListener(address string) bool {
	host, port, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	number, portErr := strconv.Atoi(port)
	return err == nil && ip != nil && !ip.IsUnspecified() && !ip.IsMulticast() && portErr == nil && number > 0 && number <= 65535
}

func (s *Service) mysqlGMRoute(r *http.Request) bool {
	if r.URL.Path == "/manage/v1/server" {
		return s.config.GameTaskName != "" && (r.Method == http.MethodGet || r.Method == http.MethodPost)
	}
	return mysqlRehearsalGMRoute(r)
}

func (s *Service) initializeMySQL() error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	db := s.store.db
	config := s.config.mysqlConnection()
	var schema, serverUUID string
	if err := db.QueryRowContext(ctx, "SELECT DATABASE(), @@server_uuid").Scan(&schema, &serverUUID); err != nil ||
		schema != config.Database || serverUUID == "" || (s.config.MySQL != nil && !strings.EqualFold(serverUUID, config.ServerUUID)) {
		return fmt.Errorf("无法验证 MySQL 的预期实例和数据库")
	}
	rows, err := db.QueryContext(ctx, "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA=DATABASE() AND ENGINE='InnoDB'")
	if err != nil {
		return fmt.Errorf("隔离 MySQL 表结构读取失败")
	}
	available := map[string]bool{}
	for rows.Next() {
		var table string
		if err = rows.Scan(&table); err != nil {
			rows.Close()
			return fmt.Errorf("隔离 MySQL 表结构读取失败")
		}
		available[table] = true
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("隔离 MySQL 表结构读取失败")
	}
	for _, table := range []string{
		"accounts", "characters", "character_wallets", "gmkit_config", "gmkit_registrations",
		"gmkit_registration_codes", "launcher_account_recovery", "launcher_security_questions", "gmkit_identity",
		"gmkit_account_logins", "gmkit_ban_rules", "gmkit_bans", "gmkit_patch_current", "gmkit_pvf_current",
		"gmkit_pvf_releases", "gmkit_cdks", "gmkit_redemptions", "gmkit_requests", "gmkit_atomic_receipts",
		"gmkit_reward_deliveries", "adventure_cn_advanced_entitlements", "gmkit_value_credits", "gmkit_mails",
		"gmkit_mail_items", "gmkit_native_mail_state", "gmkit_audit", "manager_audit", "manager_requests",
		"gmkit_cera_ledger", "manager_gold_ledger", "manager_codes", "gmkit_notices", "gmkit_announcements",
		"gmkit_announcement_receipts", "manager_config", "us90_write_gate",
	} {
		if !available[table] {
			return fmt.Errorf("隔离 MySQL 缺少 InnoDB 表 %s", table)
		}
	}
	var gate int
	if err = db.QueryRowContext(ctx, "SELECT lock_id FROM us90_write_gate WHERE lock_id=1").Scan(&gate); err != nil {
		return fmt.Errorf("隔离 MySQL 缺少共用写锁")
	}
	var triggers int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()
		AND TRIGGER_NAME IN ('gmkit_record_cera_update','manager_gold_balance_changed',
		'live_gmkit_mails_character_id_insert','live_gmkit_mails_character_id_update')`).Scan(&triggers); err != nil || triggers != 4 {
		return fmt.Errorf("隔离 MySQL 缺少迁移版账目或邮箱触发器")
	}
	if s.config.EnableJobs || s.config.MySQL != nil {
		if err := validateMySQLJobMigration(ctx, db); err != nil {
			return err
		}
	}
	identity := mysqlStorageIdentity{Backend: "mysql", Schema: schema, ServerUUID: serverUUID}
	if s.config.MySQL != nil {
		if _, _, err := launcherMaintenanceSettings(ctx, db); err != nil {
			return fmt.Errorf("正式 MySQL 缺少明确的布尔维护配置或配置无效")
		}
		s.game.mysqlIdentity = &identity
		if _, err := s.game.resolveEndpoint(ctx, 16, true); err != nil {
			var failure *apiFailure
			if !errors.As(err, &failure) || failure.Code != "game_unavailable" || s.config.GameTaskName == "" {
				return fmt.Errorf("游戏控制未确认使用同一 MySQL 实例和数据库")
			}
			state, statusErr := s.serverSnapshot(ctx)
			if statusErr != nil || !state.fullyStopped() {
				return fmt.Errorf("游戏控制不可用，且未确认固定游戏任务已完全停止")
			}
		}
	} else {
		raw, err := s.game.readEndpoint(s.config.ControlEndpointFile)
		if err != nil {
			return fmt.Errorf("隔离游戏控制端点不可用")
		}
		digest := sha256.Sum256(raw)
		s.game.endpointPin = &digest
		var peer mysqlStorageIdentity
		l := &launcherService{manager: s}
		if err = l.engine(ctx, "storage_identity", struct{}{}, &peer); err != nil || !identity.matches(peer) {
			return fmt.Errorf("隔离游戏控制未确认使用同一 MySQL 实例和数据库")
		}
	}
	s.mysqlGMAccounts = db
	s.mysqlPVF = &mySQLPVFRegistry{db: db}
	return nil
}

func mysqlRehearsalGMRoute(r *http.Request) bool {
	if r.Method == http.MethodGet && (r.URL.Path == clientReleaseAdmin || strings.HasPrefix(r.URL.Path, clientReleaseAdmin+"/")) ||
		r.Method == http.MethodPost && (r.URL.Path == clientReleaseAdmin+"/import" || r.URL.Path == clientReleaseAdmin+"/action" || r.URL.Path == clientReleaseAdmin+"/prepare" || r.URL.Path == clientReleaseAdmin+"/verify" || r.URL.Path == clientReleaseAdmin+"/save") {
		return true
	}
	switch r.Method {
	case http.MethodHead:
		return r.URL.Path == "/health"
	case http.MethodGet:
		switch r.URL.Path {
		case "/health", "/manage/v1/status", "/manage/v1/launcher-traffic", "/manage/v1/accounts", "/manage/v1/characters", "/manage/v1/audit", "/manage/v1/records", "/manage/v1/codes",
			"/manage/v1/player-reports", "/manage/v1/config/recharge", "/manage/v1/records/cleanup", "/manage/v1/launcher/patches",
			"/manage/v1/pvf/releases", "/manage/v1/pvf/source", "/manage/v1/jobs", "/manage/v1/deployment",
			"/manage/v1/deployment/binary", "/manage/v1/deployment/config", "/manage/v1/deployment/runtime", "/manage/v1/database/snapshot":
			return true
		default:
			return strings.HasPrefix(r.URL.Path, "/manage/v1/receipts/") ||
				strings.HasPrefix(r.URL.Path, "/manage/v1/config/")
		}
	case http.MethodPost:
		switch r.URL.Path {
		case "/manage/v1/preview", "/manage/v1/actions", "/manage/v1/codes", "/manage/v1/codes/state", "/manage/v1/codes/delete":
			return true
		case "/manage/v1/announcements", "/manage/v1/records/cleanup", "/manage/v1/native/coupon", "/manage/v1/pvf/releases",
			"/manage/v1/launcher/patches/upload", "/manage/v1/launcher/patches/publish", "/manage/v1/launcher/resource-signatures":
			return true
		}
		id, ok := strings.CutPrefix(r.URL.Path, "/manage/v1/player-reports/")
		if reportID, review := strings.CutSuffix(id, "/review"); ok && review && reportID != "" && !strings.Contains(reportID, "/") {
			return true
		}
	case http.MethodPut:
		switch r.URL.Path {
		case "/manage/v1/config/recharge", "/manage/v1/config/announcement.launcher", "/manage/v1/config/registration",
			"/manage/v1/config/announcement.navigation", "/manage/v1/config/announcement.chat",
			"/manage/v1/config/welfare.online", "/manage/v1/config/welfare.weekly", "/manage/v1/config/welfare.monthly",
			"/manage/v1/config/publishing", "/manage/v1/deployment/update":
			return true
		}
	}
	return false
}

func mysqlRehearsalLauncherRoute(r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.Path == clientReleasePlayer {
		return true
	}
	switch r.Method {
	case http.MethodGet:
		switch r.URL.Path {
		case "/launcher/v1/meta", "/launcher/v1/registration", "/launcher/v1/multi-open", "/launcher/v1/notices", "/launcher/v1/announcements", launcherAnnouncementStream,
			"/launcher/v1/sessions/current", "/launcher/v1/pvf/latest", "/launcher/v1/pvf/key",
			"/launcher/v1/cdk/characters", "/launcher/v1/cdk/redemptions", "/launcher/v1/recharge":
			return true
		}
		return strings.HasPrefix(r.URL.Path, "/launcher/v1/patches/")
	case http.MethodPost:
		switch r.URL.Path {
		case "/launcher/v1/accounts", "/launcher/v1/accounts/recovery", "/launcher/v1/accounts/security-recovery", "/launcher/v1/announcements/receipt",
			"/launcher/v1/sessions", "/launcher/v1/cdk/redemptions", "/launcher/v1/adventure/collection",
			"/launcher/v1/adventure/operation", "/launcher/v1/party-relay/grants", "/launcher/v1/assist":
			return true
		}
	case http.MethodDelete:
		return r.URL.Path == "/launcher/v1/sessions/current"
	}
	return false
}
