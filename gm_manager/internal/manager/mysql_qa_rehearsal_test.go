package manager

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

func TestMySQLQACooperativeWriteGate(t *testing.T) {
	if os.Getenv("USDOF_GO_MYSQL_QA") != "1" {
		t.Skip("requires the explicitly prepared loopback MySQL rehearsal schema")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	db, err := openMySQLDatabase(ctx, mySQLConnectionConfig{
		Address:     "127.0.0.1:13306",
		Database:    "us90_rehearsal_go",
		User:        os.Getenv("USDOF_GO_MYSQL_QA_USER"),
		PasswordEnv: "USDOF_GO_MYSQL_QA_PASSWORD",
		TLSMode:     "disabled",
	})
	if err != nil {
		t.Fatalf("cannot open the isolated MySQL connection: %T", err)
	}
	defer db.Close()
	var schema string
	if err = db.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&schema); err != nil || schema != "us90_rehearsal_go" {
		t.Fatal("MySQL connector did not select the rehearsal schema")
	}

	owner, ownerID := mySQLQAConnection(t, ctx, db)
	defer owner.Close()
	waiter, waiterID := mySQLQAConnection(t, ctx, db)
	defer waiter.Close()
	if ownerID == waiterID {
		t.Fatal("write-gate test needs two distinct MySQL connections")
	}
	ownerTx, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("cannot start the gate-owner transaction: %T", err)
	}
	defer ownerTx.Rollback()
	if err = lockMySQLQAWriteGate(ctx, ownerTx); err != nil {
		t.Fatalf("cannot acquire the shared write gate: %T", err)
	}
	if _, err = ownerTx.ExecContext(ctx, "UPDATE us90_go_fixture_wallet SET balance=60 WHERE wallet_id=1"); err != nil {
		t.Fatalf("cannot write the rollback fixture balance: %T", err)
	}
	if _, err = ownerTx.ExecContext(ctx, "INSERT INTO us90_go_fixture_receipt(event_name) VALUES('rolled_back')"); err != nil {
		t.Fatalf("cannot write the rollback fixture receipt: %T", err)
	}

	waiterTx, err := waiter.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("cannot start the waiting transaction: %T", err)
	}
	defer waiterTx.Rollback()
	waited := make(chan error, 1)
	started := time.Now()
	go func() { waited <- lockMySQLQAWriteGate(ctx, waiterTx) }()

	const lockWaitSQL = `SELECT COUNT(*) FROM performance_schema.data_lock_waits AS w
JOIN performance_schema.threads AS waiting_thread ON waiting_thread.THREAD_ID=w.REQUESTING_THREAD_ID
JOIN performance_schema.threads AS owner_thread ON owner_thread.THREAD_ID=w.BLOCKING_THREAD_ID
WHERE waiting_thread.PROCESSLIST_ID=? AND owner_thread.PROCESSLIST_ID=?`
	observation, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pending int
		if err = db.QueryRowContext(observation, lockWaitSQL, waiterID, ownerID).Scan(&pending); err != nil {
			t.Fatalf("cannot observe the InnoDB lock wait: %T", err)
		}
		if pending > 0 {
			break
		}
		select {
		case result := <-waited:
			t.Fatalf("second transaction finished before the owner released the gate: %T", result)
		case <-observation.Done():
			t.Fatal("InnoDB did not report contention on the write gate")
		case <-ticker.C:
		}
	}
	if err = ownerTx.Rollback(); err != nil {
		t.Fatalf("cannot roll back the gate owner: %T", err)
	}
	select {
	case err = <-waited:
		if err != nil {
			t.Fatalf("waiting transaction could not acquire the released gate: %T", err)
		}
	case <-ctx.Done():
		t.Fatal("waiting transaction did not acquire the released gate")
	}
	var balance, rollbackRows int
	if err = waiterTx.QueryRowContext(ctx, "SELECT balance FROM us90_go_fixture_wallet WHERE wallet_id=1").Scan(&balance); err != nil || balance != 100 {
		t.Fatal("waiting transaction did not see the restored balance")
	}
	if err = waiterTx.QueryRowContext(ctx, "SELECT COUNT(*) FROM us90_go_fixture_receipt WHERE event_name='rolled_back'").Scan(&rollbackRows); err != nil || rollbackRows != 0 {
		t.Fatal("rolled-back receipt remained visible")
	}
	if _, err = waiterTx.ExecContext(ctx, "UPDATE us90_go_fixture_wallet SET balance=80 WHERE wallet_id=1"); err != nil {
		t.Fatalf("cannot write the committed fixture balance: %T", err)
	}
	if _, err = waiterTx.ExecContext(ctx, "INSERT INTO us90_go_fixture_receipt(event_name) VALUES('committed')"); err != nil {
		t.Fatalf("cannot write the committed fixture receipt: %T", err)
	}
	if err = waiterTx.Commit(); err != nil {
		t.Fatalf("cannot commit the waiting transaction: %T", err)
	}
	var receiptRows int
	if err = db.QueryRowContext(ctx, `SELECT balance,(SELECT COUNT(*) FROM us90_go_fixture_receipt WHERE event_name='committed')
FROM us90_go_fixture_wallet WHERE wallet_id=1`).Scan(&balance, &receiptRows); err != nil || balance != 80 || receiptRows != 1 {
		t.Fatal("committed balance and receipt did not persist together")
	}
	t.Logf("MySQL InnoDB wait observed, owner rollback verified, waiter committed balance=%d receipts=%d elapsed=%s", balance, receiptRows, time.Since(started).Round(time.Millisecond))
}

func mySQLQAConnection(t *testing.T, ctx context.Context, db *sql.DB) (*sql.Conn, int64) {
	t.Helper()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("cannot reserve the MySQL connection: %T", err)
	}
	var id int64
	if err = conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		_ = conn.Close()
		t.Fatalf("cannot read the MySQL connection ID: %T", err)
	}
	return conn, id
}

func lockMySQLQAWriteGate(ctx context.Context, tx *sql.Tx) error {
	var gateID int
	return tx.QueryRowContext(ctx, "SELECT lock_id FROM us90_write_gate WHERE lock_id=1 FOR UPDATE").Scan(&gateID)
}
