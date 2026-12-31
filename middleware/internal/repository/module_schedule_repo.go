package repository

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// ===================== Scheduler per modul integrasi =====================
//
// Setiap modul (tarik GL/payment/aset dari SAP, kirim dokumen PO/GRN/KMK/... ke SAP, tulis ke Maximo, dst.)
// punya mode sendiri: AUTO (dijalankan scheduler tiap interval) atau MANUAL (hanya lewat tombol "Jalankan").
// Definisi modul ada di kode (service.ModuleDefs); tabel ini hanya menyimpan pengaturan & status terakhir.

const moduleScheduleDDL = `
CREATE TABLE IF NOT EXISTS integration_module_schedules (
    code              VARCHAR(40) PRIMARY KEY,
    mode              VARCHAR(10) NOT NULL DEFAULT 'AUTO' CHECK (mode IN ('AUTO','MANUAL','REALTIME')),
    interval_minutes  INT NOT NULL DEFAULT 60 CHECK (interval_minutes BETWEEN 1 AND 10080),
    schedule_type     VARCHAR(20) NOT NULL DEFAULT 'INTERVAL',
    interval_value    INT NOT NULL DEFAULT 1,
    interval_unit     VARCHAR(16) NOT NULL DEFAULT 'MINUTES',
    run_time          VARCHAR(8) NOT NULL DEFAULT '00:00',
    weekly_days       VARCHAR(40) NOT NULL DEFAULT '',
    monthly_days      VARCHAR(100) NOT NULL DEFAULT '',
    cron_expr         VARCHAR(100) NOT NULL DEFAULT '',
    last_run_at       TIMESTAMP WITH TIME ZONE,
    last_status       VARCHAR(10),
    last_message      TEXT,
    last_trigger      VARCHAR(10),
    last_duration_ms  BIGINT,
    updated_by        VARCHAR(100),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
`

// DocumentQueuedChannel adalah channel LISTEN/NOTIFY Postgres yang berbunyi setiap ada dokumen baru masuk
// antrean kirim (status menjadi 'pending'), apa pun jalurnya: tarik staging Maximo, upload KMK/reimbursement,
// approve aset, atau tombol Retry di Panel. Payload = doc_type (huruf besar). Dipakai mode REALTIME.
const DocumentQueuedChannel = "documents_queued"

// moduleScheduleRealtimeDDL: izinkan mode REALTIME, kolom batas record per eksekusi, jadwal dinamis, dan trigger notifikasi antrean.
const moduleScheduleRealtimeDDL = `
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS batch_limit INT;
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS schedule_type VARCHAR(20) NOT NULL DEFAULT 'INTERVAL';
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS interval_value INT;
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS interval_unit VARCHAR(16) NOT NULL DEFAULT 'MINUTES';
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS run_time VARCHAR(8) NOT NULL DEFAULT '00:00';
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS weekly_days VARCHAR(40) NOT NULL DEFAULT '';
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS monthly_days VARCHAR(100) NOT NULL DEFAULT '';
ALTER TABLE integration_module_schedules ADD COLUMN IF NOT EXISTS cron_expr VARCHAR(100) NOT NULL DEFAULT '';
UPDATE integration_module_schedules
SET interval_value = GREATEST(COALESCE(interval_minutes, 1), 1)
WHERE interval_value IS NULL OR interval_value <= 0;
ALTER TABLE integration_module_schedules ALTER COLUMN interval_value SET DEFAULT 1;
ALTER TABLE integration_module_schedules ALTER COLUMN interval_value SET NOT NULL;
ALTER TABLE integration_module_schedules DROP CONSTRAINT IF EXISTS integration_module_schedules_mode_check;
ALTER TABLE integration_module_schedules ADD CONSTRAINT integration_module_schedules_mode_check
    CHECK (mode IN ('AUTO','MANUAL','REALTIME'));

CREATE OR REPLACE FUNCTION notify_document_queued() RETURNS trigger AS $$
BEGIN
    IF NEW.status = 'pending' AND COALESCE(NEW.is_sent, FALSE) = FALSE
       AND (TG_OP = 'INSERT' OR OLD.status IS DISTINCT FROM 'pending' OR COALESCE(OLD.is_sent, FALSE) = TRUE) THEN
        PERFORM pg_notify('` + DocumentQueuedChannel + `', UPPER(NEW.doc_type));
    END IF;
    RETURN NULL;
END $$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER trg_documents_queued
    AFTER INSERT OR UPDATE OF status, is_sent ON documents
    FOR EACH ROW EXECUTE FUNCTION notify_document_queued();
`

// ListenDocumentQueue mendengarkan notifikasi dokumen masuk antrean dan memanggil onQueued(docType) untuk
// setiap notifikasi. Memakai koneksi khusus (bukan dari pool) dan otomatis menyambung ulang bila putus.
// Berjalan sampai ctx selesai.
func (r *PostgresRepository) ListenDocumentQueue(ctx context.Context, onQueued func(docType string)) {
	if r == nil || r.Pool == nil {
		return
	}
	for ctx.Err() == nil {
		err := r.listenDocumentQueueOnce(ctx, onQueued)
		if ctx.Err() != nil {
			return
		}
		log.Printf("[WARN] [SCHEDULER] Listener antrean dokumen terputus: %v (sambung ulang 5 detik lagi)", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *PostgresRepository) listenDocumentQueueOnce(ctx context.Context, onQueued func(string)) error {
	conn, err := pgx.ConnectConfig(ctx, r.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+DocumentQueuedChannel); err != nil {
		return err
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		onQueued(n.Payload)
	}
}

// ModuleSchedule adalah pengaturan + status terakhir satu modul integrasi.
type ModuleSchedule struct {
	Code            string     `json:"code"`
	Mode            string     `json:"mode"` // AUTO / MANUAL / REALTIME
	IntervalMinutes int        `json:"interval_minutes"`
	ScheduleType    string     `json:"schedule_type"`          // INTERVAL / DAILY / WEEKLY / MONTHLY / CRON
	IntervalValue   int        `json:"interval_value"`         // nilai angka interval (min 1)
	IntervalUnit    string     `json:"interval_unit"`          // SECONDS / MINUTES / HOURS / DAYS / WEEKS / MONTHS
	RunTime         string     `json:"run_time,omitempty"`     // HH:MM atau HH:MM:SS (DAILY/WEEKLY/MONTHLY)
	WeeklyDays      string     `json:"weekly_days,omitempty"`  // pisah koma "1,3,5" (0=Sun..6=Sat)
	MonthlyDays     string     `json:"monthly_days,omitempty"` // pisah koma "1,15,L"
	CronExpr        string     `json:"cron_expr,omitempty"`    // cron 5-field atau 6-field (dengan detik)
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastStatus      string     `json:"last_status,omitempty"` // OK / ERROR
	LastMessage     string     `json:"last_message,omitempty"`
	LastTrigger     string     `json:"last_trigger,omitempty"` // AUTO / MANUAL / REALTIME
	LastDurationMs  int64      `json:"last_duration_ms,omitempty"`
	BatchLimit      int        `json:"batch_limit,omitempty"` // modul yang membatasi jumlah record per eksekusi
	UpdatedBy       string     `json:"updated_by,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// EnsureModuleSchedules membuat tabel dan menambahkan baris default untuk modul yang belum ada
// (baris yang sudah ada tidak diubah, sehingga pengaturan dari Panel tidak tertimpa saat restart).
func (r *PostgresRepository) EnsureModuleSchedules(ctx context.Context, defaults []ModuleSchedule) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	if _, err := r.Pool.Exec(ctx, moduleScheduleDDL); err != nil {
		return err
	}
	if _, err := r.Pool.Exec(ctx, moduleScheduleRealtimeDDL); err != nil {
		return fmt.Errorf("pasang mode realtime: %w", err)
	}
	for _, d := range defaults {
		schedType := d.ScheduleType
		if schedType == "" {
			schedType = "INTERVAL"
		}
		ivVal := d.IntervalValue
		if ivVal <= 0 {
			ivVal = d.IntervalMinutes
		}
		if ivVal <= 0 {
			ivVal = 1
		}
		ivUnit := d.IntervalUnit
		if ivUnit == "" {
			ivUnit = "MINUTES"
		}
		runTime := d.RunTime
		if runTime == "" {
			runTime = "00:00"
		}
		if _, err := r.Pool.Exec(ctx, `
			INSERT INTO integration_module_schedules (
				code, mode, interval_minutes, schedule_type, interval_value, interval_unit,
				run_time, weekly_days, monthly_days, cron_expr, batch_limit, updated_by
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11::int, 0), 'seed')
			ON CONFLICT (code) DO NOTHING`,
			d.Code, d.Mode, d.IntervalMinutes, schedType, ivVal, ivUnit,
			runTime, d.WeeklyDays, d.MonthlyDays, d.CronExpr, d.BatchLimit); err != nil {
			return err
		}
	}
	return nil
}

const moduleScheduleCols = `code, mode, interval_minutes, last_run_at, COALESCE(last_status, ''), COALESCE(last_message, ''),
	COALESCE(last_trigger, ''), COALESCE(last_duration_ms, 0), COALESCE(updated_by, ''), updated_at, COALESCE(batch_limit, 0),
	COALESCE(NULLIF(schedule_type, ''), 'INTERVAL'), GREATEST(COALESCE(interval_value, interval_minutes, 1), 1),
	COALESCE(NULLIF(interval_unit, ''), 'MINUTES'), COALESCE(run_time, '00:00'), COALESCE(weekly_days, ''),
	COALESCE(monthly_days, ''), COALESCE(cron_expr, '')`

func scanModuleSchedule(row pgx.Row) (ModuleSchedule, error) {
	var m ModuleSchedule
	err := row.Scan(&m.Code, &m.Mode, &m.IntervalMinutes, &m.LastRunAt, &m.LastStatus, &m.LastMessage,
		&m.LastTrigger, &m.LastDurationMs, &m.UpdatedBy, &m.UpdatedAt, &m.BatchLimit,
		&m.ScheduleType, &m.IntervalValue, &m.IntervalUnit, &m.RunTime, &m.WeeklyDays, &m.MonthlyDays, &m.CronExpr)
	return m, err
}

// ListModuleSchedules mengembalikan pengaturan semua modul, di-key per kode.
func (r *PostgresRepository) ListModuleSchedules(ctx context.Context) (map[string]ModuleSchedule, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `SELECT `+moduleScheduleCols+` FROM integration_module_schedules`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ModuleSchedule{}
	for rows.Next() {
		m, err := scanModuleSchedule(rows)
		if err != nil {
			return nil, err
		}
		out[m.Code] = m
	}
	return out, rows.Err()
}

// UpdateModuleSchedule mengubah mode, interval & batas record (0 = tidak diubah) satu modul (legacy API).
func (r *PostgresRepository) UpdateModuleSchedule(ctx context.Context, code, mode string, intervalMinutes, batchLimit int, updatedBy string) (ModuleSchedule, error) {
	return r.UpdateModuleScheduleConfig(ctx, ModuleSchedule{
		Code:            code,
		Mode:            mode,
		IntervalMinutes: intervalMinutes,
		ScheduleType:    "INTERVAL",
		IntervalValue:   intervalMinutes,
		IntervalUnit:    "MINUTES",
		BatchLimit:      batchLimit,
		UpdatedBy:       updatedBy,
	})
}

// UpdateModuleScheduleConfig menyimpan seluruh konfigurasi jadwal dinamis satu modul.
func (r *PostgresRepository) UpdateModuleScheduleConfig(ctx context.Context, in ModuleSchedule) (ModuleSchedule, error) {
	if r.Pool == nil {
		return ModuleSchedule{}, fmt.Errorf("postgres pool not available")
	}
	m, err := scanModuleSchedule(r.Pool.QueryRow(ctx, `
		UPDATE integration_module_schedules
		SET mode = $2,
		    interval_minutes = $3,
		    schedule_type = $4,
		    interval_value = $5,
		    interval_unit = $6,
		    run_time = $7,
		    weekly_days = $8,
		    monthly_days = $9,
		    cron_expr = $10,
		    updated_by = NULLIF($11::text, ''),
		    updated_at = NOW(),
		    batch_limit = COALESCE(NULLIF($12::int, 0), batch_limit)
		WHERE code = $1
		RETURNING `+moduleScheduleCols,
		in.Code, in.Mode, in.IntervalMinutes, in.ScheduleType, in.IntervalValue, in.IntervalUnit,
		in.RunTime, in.WeeklyDays, in.MonthlyDays, in.CronExpr, in.UpdatedBy, in.BatchLimit))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// RecordModuleRun menyimpan hasil eksekusi terakhir sebuah modul.
func (r *PostgresRepository) RecordModuleRun(ctx context.Context, code string, startedAt time.Time, trigger, status, message string) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	if len(message) > 2000 {
		message = message[:2000] + "…"
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE integration_module_schedules
		SET last_run_at = $2, last_trigger = $3, last_status = $4, last_message = $5, last_duration_ms = $6
		WHERE code = $1`, code, startedAt, trigger, status, message, time.Since(startedAt).Milliseconds())
	return err
}
