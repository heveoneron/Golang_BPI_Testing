# BPI Middleware — Standalone Live Production Deployment (`live-service/`)

Folder ini berisi paket deployment **Live Production** yang terisolasi penuh dari environment Dev/UAT (`bpi_middleware_db`). Folder ini dapat disalin utuh ke server Live setelah menjalankan skrip sinkronisasi aplikasi.

---

## 1. Arsitektur & Isolasi Live

| Komponen | Container Name | Default Port (Coexist) | Dedicated Server Port |
|---|---|---|---|
| PostgreSQL 16 (`bpi_middleware_live`) | `bpi-postgres-live` | `5433` | `5432` |
| Middleware Engine (`APP_ENV=live`) | `bpi-middleware-live` | `8086` | `8085` |
| Web Management Panel (`APP_ENV=live`) | `bpi-middleware-panel-live` | `8092` | `8091` |

- **Volume terisolasi**: `bpi_postgres_live_data`
- **Network terisolasi**: `bpi_live_network`
- **Init SQL otomatis** (hanya berjalan saat volume DB pertama kali dibuat):
  1. `initdb/01_schema.sql` — DDL inti bersih (tanpa data dummy/UAT atau kredensial hardcoded).
  2. `initdb/02_finance.sql` — DDL RICEF 1–9, enhancement idempotency, close period, dan trigger `trg_documents_queued`.
  3. `initdb/03_master_seed.sql` — Master mapping bersih (274 `material_config_mappings`, 9 `valuation_class_gl_mappings`, 35 `uom_mappings`, 22 `reimbursement_gl_mappings`, 4 `gl_document_types`, 1 `bp_group_mappings`, 5 `recon_account_mappings`, 1 `master_offsetting_accounts`, 7 `exchange_rate_allowed_currencies`, 13 `table_api_mappings`, 5 `seed_history`, 82 `sap_default_values`, template `configs`, 19 `sap_endpoints` dengan host placeholder & kredensial kosong, 14 `integration_module_schedules` berstatus `MANUAL`, `scheduler_configs` nonaktif, `backup_schedules` aktif untuk `bpi_middleware_live`, serta `asset_acq_doc_seq` mulai dari `1`).
- **Tabel transaksional mulai KOSONG (`0` rows)**: `staging_documents`, `documents`, `sap_sync_tracker`, `employee_vendor_mappings`, `vendor_bank_accounts`, `sap_fixed_assets`, `sap_gl_line_items`, `sap_payment_proposals`, `sap_supplier_invoices`, `maximo_invoice_exports`, `asset_acquisitions`, `asset_acquisition_prints`, `budget_masters`, `budget_adjustments`, `budget_transaction_locks`, `reimbursement_requests`, `excel_upload_batches`, `exchange_rate_log_headers`, `exchange_rate_logs`, `exchange_rate_transactions`, `stg_po_outstanding_legacy`, `stg_po_dp_condition_uploads`, `integration_logs`, `system_logs`, dan `users` (admin awal dibuat otomatis oleh Panel dari `PANEL_ADMIN_USER` / `PANEL_ADMIN_PASS`).

> **Catatan Git**: `live-service/app/`, `live-service/.env`, `live-service/logs/`, dan `live-service/backups/` di-ignore di `.gitignore` agar source code tidak terduplikasi di Git dan rahasia produksi tidak ter-commit. Jalankan `sync-from-dev` sebelum memindahkan `live-service/` ke server Live.

---

## 2. Langkah Persiapan & Deploy ke Server Live

### Step 1: Sinkronkan Source Code + Vendor dari Workspace Utama
Jalankan dari root repo atau dari dalam `live-service/scripts/`:

**Windows (PowerShell):**
```powershell
.\live-service\scripts\sync-from-dev.ps1
```

**Linux / macOS:**
```bash
chmod +x live-service/scripts/sync-from-dev.sh
./live-service/scripts/sync-from-dev.sh
```

Skrip akan menyalin `middleware/` dan `middleware-panel/` (termasuk `vendor/`) ke `live-service/app/` sambil mengecualikan `.env`, `.env.*` (kecuali `.env.example`), `logs/`, `*.exe`, `.git/`, dan `tmp/`.

*(Opsional)* Jika ingin memindahkan paket ke server Linux lain, salin folder `live-service/` (yang kini sudah berisi `app/`) ke server target (mis. `/opt/bpi-live/`).

### Step 2: Buat dan Isi `live-service/.env`
```bash
cd live-service
cp .env.example .env
```

Isi seluruh variabel wajib di `.env` (jangan biarkan nilai `CHANGE_ME_*` atau placeholder):
- **Ports**: Biarkan `5433/8086/8092` jika berjalan berdampingan dengan Dev di host yang sama, atau ubah ke `5432/8085/8091` di server Live khusus.
- **Database**: `POSTGRES_DB=bpi_middleware_live`, `POSTGRES_PASSWORD=<password_kuat>`
- **Security**:
  - `ENGINE_API_KEY=<random_hex_64>` (dipakai bersama antara Engine & Panel)
  - `SESSION_SECRET=<random_hex_64>`
  - `PANEL_ADMIN_PASS=<password_admin_awal>`
- **IBM Maximo Live**: `SQL_CONN_STRING=sqlserver://...`
- **SAP Production**: `SAP_BASE_URL=https://<host-sap-prod>`, `SAP_USER=...`, `SAP_PASS=...`, `FIN_SAP_ALLOWED_HOSTS=<host-sap-prod>`
- **Cutover Safety**:
  - `SCHEDULER_DEFAULT_MODE=MANUAL`
  - `AUTO_PULL_ENABLED=false`
  - `PULL_MIN_DATE=YYYY-MM-DD` (tanggal cutover Go-Live agar transaksi historis/UAT di Maximo tidak ikut tertarik)

> **Fail-Fast Guards (`APP_ENV=live`)**:
> Engine & Panel akan menolak startup (`log.Fatalf`) jika `POSTGRES_DB` / `DB_NAME` mengarah ke `bpi_middleware_db`, `SAP_BASE_URL` masih kosong/`MOCK`, `SQL_CONN_STRING` kosong, `ENGINE_API_KEY` kosong, atau `SESSION_SECRET` kosong/masih default contoh.

### Step 3: Build & Jalankan Stack Live
```bash
docker compose up -d --build
docker compose ps
```

Pastikan ketiga container (`bpi-postgres-live`, `bpi-middleware-live`, `bpi-middleware-panel-live`) berstatus `Up` / `healthy`:
```bash
docker compose logs -f middleware middleware-panel
```

---

## 3. Go-Live Smoke-Test Runbook

Lakukan checklist berikut sebelum menyalakan scheduler otomatis:

1. **Verifikasi Environment Badge di Panel**
   - Buka `http://<HOST>:<PANEL_PORT>` (default `http://localhost:8092`), login dengan `PANEL_ADMIN_USER` / `PANEL_ADMIN_PASS` (atau LDAP jika `LDAP_ENABLED=true`).
   - Pastikan sidebar menampilkan badge merah **`LIVE PRODUCTION`** dan nama DB **`bpi_middleware_live`**.

2. **Verifikasi Kebersihan Database**
   ```bash
   docker exec -it bpi-postgres-live psql -U postgres -d bpi_middleware_live -c "
   SELECT 'documents' AS tbl, count(*) FROM documents
   UNION ALL SELECT 'staging_documents', count(*) FROM staging_documents
   UNION ALL SELECT 'sap_sync_tracker', count(*) FROM sap_sync_tracker
   UNION ALL SELECT 'employee_vendor_mappings', count(*) FROM employee_vendor_mappings
   UNION ALL SELECT 'sap_gl_line_items', count(*) FROM sap_gl_line_items
   UNION ALL SELECT 'material_config_mappings', count(*) FROM material_config_mappings
   UNION ALL SELECT 'sap_endpoints', count(*) FROM sap_endpoints;
   SELECT last_value, is_called FROM asset_acq_doc_seq;"
   ```
   Pastikan seluruh tabel transaksional bernilai `0` dan `asset_acq_doc_seq` mulai dari `1` (`is_called = f`).

3. **Set Host & Kredensial SAP Production**
   - Buka **Panel > SAP Integration** (atau panggil `PUT /api/v1/finance/sap-environment` dengan header `X-API-Key`).
   - Isi `base_url`, `username`, dan `password` Production untuk masing-masing endpoint SAP, lalu klik **Test Connection** untuk memastikan HTTP 200 / CSRF token berhasil.

4. **Verifikasi Default Value & Mapping**
   - Periksa **Panel > Configuration > Default Value** (pastikan `FIN_COMPANY_CODE`, `PO_COMPANY_CODE`, `PRODUCT_PLANTS`, `GRN_PLANT_MAP`, dll. sesuai konfigurasi Production).
   - Periksa **Panel > Scheduler** — pastikan seluruh 14 modul berstatus **`MANUAL`**.

5. **Uji Coba Terkendali (Manual Trigger)**
   - Uji `GET http://<HOST>:<MIDDLEWARE_PORT>/api/v1/health`.
   - Jalankan **1 siklus manual** pada `MAXIMO_PULL` / `PUSH_*` atau uji tarik master `FIXED_ASSET` (`ASSET_PULL`) dan verifikasi hasilnya di **Tracking Data** serta **Integration Logs**.

6. **Cutover ke Mode Otomatis**
   - Setelah smoke test berhasil, ubah mode modul yang diperlukan di **Panel > Scheduler** dari `MANUAL` ke `AUTO` / `REALTIME` sesuai runbook operasional.

---

## 4. Backup & Restore Database Live

### Menjalankan Backup Manual / Terjadwal (Host Cron / Task Scheduler)
**Linux (cron harian jam 02:00):**
```bash
chmod +x live-service/scripts/backup-live-db.sh
# Contoh crontab: 0 2 * * * /opt/bpi-live/live-service/scripts/backup-live-db.sh 14 >> /opt/bpi-live/live-service/logs/backup.log 2>&1
./live-service/scripts/backup-live-db.sh 7
```

**Windows (PowerShell / Task Scheduler):**
```powershell
.\live-service\scripts\backup-live-db.ps1 -RetentionDays 7
```

File dump terkompresi disimpan di `live-service/backups/bpi_middleware_live_YYYYMMDD_HHMMSS.dump` dengan pembersihan otomatis sesuai parameter retensi.

### Restore dari File Dump
```bash
docker exec -i bpi-postgres-live pg_restore -U postgres -d bpi_middleware_live --clean --if-exists /backups/<nama_file>.dump
```
