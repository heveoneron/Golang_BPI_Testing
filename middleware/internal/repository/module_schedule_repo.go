package repository

import (
	"context"
	"errors"
	"fmt"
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
    mode              VARCHAR(10) NOT NULL DEFAULT 'AUTO' CHECK (mode IN ('AUTO','MANUAL')),
    interval_minutes  INT NOT NULL DEFAULT 60 CHECK (interval_minutes BETWEEN 1 AND 10080),
    last_run_at       TIMESTAMP WITH TIME ZONE,
    last_status       VARCHAR(10),
    last_message      TEXT,
    last_trigger      VARCHAR(10),
    last_duration_ms  BIGINT,
    updated_by        VARCHAR(100),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
`

// ModuleSchedule adalah pengaturan + status terakhir satu modul integrasi.
type ModuleSchedule struct {
	Code            string     `json:"code"`
	Mode            string     `json:"mode"` // AUTO / MANUAL
	IntervalMinutes int        `json:"interval_minutes"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastStatus      string     `json:"last_status,omitempty"` // OK / ERROR
	LastMessage     string     `json:"last_message,omitempty"`
	LastTrigger     string     `json:"last_trigger,omitempty"` // AUTO / MANUAL
	LastDurationMs  int64      `json:"last_duration_ms,omitempty"`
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
	for _, d := range defaults {
		if _, err := r.Pool.Exec(ctx, `
			INSERT INTO integration_module_schedules (code, mode, interval_minutes, updated_by)
			VALUES ($1, $2, $3, 'seed') ON CONFLICT (code) DO NOTHING`, d.Code, d.Mode, d.IntervalMinutes); err != nil {
			return err
		}
	}
	return nil
}

const moduleScheduleCols = `code, mode, interval_minutes, last_run_at, COALESCE(last_status, ''), COALESCE(last_message, ''),
	COALESCE(last_trigger, ''), COALESCE(last_duration_ms, 0), COALESCE(updated_by, ''), updated_at`

func scanModuleSchedule(row pgx.Row) (ModuleSchedule, error) {
	var m ModuleSchedule
	err := row.Scan(&m.Code, &m.Mode, &m.IntervalMinutes, &m.LastRunAt, &m.LastStatus, &m.LastMessage,
		&m.LastTrigger, &m.LastDurationMs, &m.UpdatedBy, &m.UpdatedAt)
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

// UpdateModuleSchedule mengubah mode & interval satu modul.
func (r *PostgresRepository) UpdateModuleSchedule(ctx context.Context, code, mode string, intervalMinutes int, updatedBy string) (ModuleSchedule, error) {
	if r.Pool == nil {
		return ModuleSchedule{}, fmt.Errorf("postgres pool not available")
	}
	m, err := scanModuleSchedule(r.Pool.QueryRow(ctx, `
		UPDATE integration_module_schedules
		SET mode = $2, interval_minutes = $3, updated_by = NULLIF($4::text, ''), updated_at = NOW()
		WHERE code = $1
		RETURNING `+moduleScheduleCols, code, mode, intervalMinutes, updatedBy))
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
