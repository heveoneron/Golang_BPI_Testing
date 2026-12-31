package service

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// ===================== Scheduler per modul integrasi =====================
//
// Menggantikan worker env lama (AUTO_PULL_ENABLED/PULL_*, FIN_PULL_*, FIN_INV_*, FIN_MAXIMO_EXPORT_ENABLED,
// push worker 1 menit). Env & pengaturan lama hanya dipakai sebagai nilai awal saat baris modul pertama kali
// dibuat; setelah itu semuanya diatur dari Panel > Scheduler.

const (
	ModeAuto     = "AUTO"
	ModeManual   = "MANUAL"
	ModeRealtime = "REALTIME" // jalan begitu ada data baru (modul kirim) / dibaca tiap ±10 detik (staging Maximo)

	// realtimeDebounce: jeda singkat setelah notifikasi pertama agar dokumen yang masuk bersamaan dikirim sekaligus.
	realtimeDebounce = 2 * time.Second
	// realtimePollEvery: modul baca staging (tanpa notifikasi dari sumber) dibaca sesering ini saat mode REALTIME.
	realtimePollEvery = 10 * time.Second
)

// ModuleDef mendefinisikan satu modul integrasi yang bisa dijadwalkan.
type ModuleDef struct {
	Code            string   `json:"-"` // kode tampil lewat ModuleSchedule.Code
	Name            string   `json:"name"`
	RICEF           string   `json:"ricef,omitempty"`
	Direction       string   `json:"direction"`
	Description     string   `json:"description"`
	Group           string   `json:"group"`               // push / pull / export
	DocTypes        []string `json:"doc_types,omitempty"` // modul push: tipe dokumen di tabel documents
	Realtime        bool     `json:"realtime"`            // modul mendukung mode REALTIME
	Batch           bool     `json:"batch"`               // modul memakai batas record per eksekusi (batch_limit)
	DefaultMode     string   `json:"-"`
	DefaultInterval int      `json:"-"`
	DefaultBatch    int      `json:"-"`
}

// ModuleStatus adalah definisi + pengaturan + status untuk ditampilkan di Panel.
type ModuleStatus struct {
	ModuleDef
	repository.ModuleSchedule
	Running   bool       `json:"running"`
	NextRunAt *time.Time `json:"next_run_at,omitempty"`
	Pending   int        `json:"pending,omitempty"` // modul push: jumlah dokumen menunggu kirim
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "on") || strings.EqualFold(v, "yes")
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil && v > 0 {
		return v
	}
	return def
}

func modeOf(auto bool) string {
	if auto {
		return ModeAuto
	}
	return ModeManual
}

func schedulerDefaultManual() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("SCHEDULER_DEFAULT_MODE")), ModeManual)
}

// ModuleDefs mengembalikan daftar modul (urutan tampilan). Nilai default diambil dari env lama.
func ModuleDefs() []ModuleDef {
	finPull := modeOf(envBool("FIN_PULL_ENABLED", true))
	finPullEvery := envInt("FIN_PULL_INTERVAL_MINUTES", 60)
	defs := []ModuleDef{
		// Maximo -> Middleware (ambil data sumber)
		{Code: "MAXIMO_PULL", Name: "Maximo queue", Direction: "Maximo → Middleware", Group: "source",
			Description: "Read mxout_inter_trans (PO, item, vendor, receipt, GI, stock adj) from Maximo SQL Server and queue it for sending",
			Batch:       true, DefaultMode: modeOf(envBool("AUTO_PULL_ENABLED", true)), DefaultInterval: envInt("PULL_INTERVAL_MINUTES", 3),
			DefaultBatch: envInt("PULL_BATCH_LIMIT", 1)},

		// Middleware -> SAP (kirim antrean dokumen)
		{Code: "PUSH_PO", Name: "Purchase Order", Direction: "Maximo → SAP", Group: "push",
			Description: "Send POs and PO changes to SAP", DocTypes: []string{"PO", "AXMXPO", "PR", "PO_CHANGE", "PO_CHANGE_SEQUENTIAL"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_GRN", Name: "Goods Receipt", Direction: "Maximo → SAP", Group: "push",
			Description: "Send GRNs, service receipts and GR cancellations to SAP",
			DocTypes:    []string{"GRN", "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_PRODUCT", Name: "Product / Item", Direction: "Maximo → SAP", Group: "push",
			Description: "Send material master to SAP", DocTypes: []string{"PRODUCT", "ITEM", "AXITEM"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_BP", Name: "Business Partner", Direction: "Maximo → SAP", Group: "push",
			Description: "Send vendors (BP) to SAP", DocTypes: []string{"BP", "AXVENDOR", "VENDOR", "COMPANIES"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_BUDGET", Name: "Budget", RICEF: "RICEF 1", Direction: "Maximo → SAP", Group: "push",
			Description: "Send budget supplements and transfers to SAP", DocTypes: []string{"BUDGET", "AXMXBUDGET"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_JOURNAL", Name: "Inventory journal", RICEF: "RICEF 2", Direction: "Maximo → SAP", Group: "push",
			Description: "Send goods issue and stock adjustment journals to SAP", DocTypes: []string{"JOURNAL_GI", "JOURNAL_ADJ"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_KMK", Name: "KMK rates", RICEF: "RICEF 6", Direction: "Middleware → SAP", Group: "push",
			Description: "Send KMK rates ($batch) to SAP", DocTypes: []string{"EXCHANGE_RATE"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_REIMBURSEMENT", Name: "Reimbursement", RICEF: "RICEF 7", Direction: "Middleware → SAP", Group: "push",
			Description: "Send reimbursement supplier invoices to SAP", DocTypes: []string{"SUPPLIER_INVOICE"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_ASSET_ACQ", Name: "Asset acquisition", RICEF: "RICEF 8", Direction: "Middleware → SAP", Group: "push",
			Description: "Send approved asset acquisitions to SAP", DocTypes: []string{"ASSET_ACQ"},
			DefaultMode: ModeAuto, DefaultInterval: 1},

		// SAP -> Middleware
		{Code: "GL_PULL", Name: "G/L line items", RICEF: "RICEF 3/4", Direction: "SAP → Middleware", Group: "pull",
			Description: "Pull GLAccountLineItem for active G/L document types",
			DefaultMode: finPull, DefaultInterval: finPullEvery},
		{Code: "PAYMENT_PULL", Name: "Payment proposals", RICEF: "RICEF 5", Direction: "SAP → Middleware", Group: "pull",
			Description: "Pull payment proposals from SAP", DefaultMode: finPull, DefaultInterval: finPullEvery},
		{Code: "ASSET_PULL", Name: "Fixed assets", RICEF: "RICEF 9", Direction: "SAP → Middleware", Group: "pull",
			Description: "Pull fixed asset master from SAP", DefaultMode: finPull, DefaultInterval: finPullEvery},

		// Middleware -> Maximo
		{Code: "MAXIMO_EXPORT", Name: "G/L to Maximo", RICEF: "RICEF 3/4", Direction: "Middleware → Maximo", Group: "export",
			Description: "Write G/L line items (types marked Send to Maximo) to Maximo mxinvoice",
			DefaultMode: modeOf(envBool("FIN_MAXIMO_EXPORT_ENABLED", false)), DefaultInterval: finPullEvery},
	}
	// Real time: semua modul kirim (dipicu notifikasi antrean dokumen) dan ambil data Maximo (dibaca ±10 detik).
	// Tarik dari SAP & kirim ke Maximo tidak didukung karena sumbernya tidak memberi tahu bila ada data baru.
	forceManual := schedulerDefaultManual()
	for i := range defs {
		defs[i].Realtime = defs[i].Group == "push" || defs[i].Group == "source"
		if forceManual {
			defs[i].DefaultMode = ModeManual
		}
	}
	return defs
}

// ModuleScheduler menjalankan modul AUTO sesuai interval dan modul apa pun saat dipicu manual.
type ModuleScheduler struct {
	Repo *repository.PostgresRepository
	Sync *SyncService
	Fin  *FinanceService

	defs    []ModuleDef
	byCode  map[string]ModuleDef
	mu      sync.Mutex
	running map[string]bool
	started time.Time

	typeToModule map[string]string        // tipe dokumen (huruf besar) -> kode modul push
	kicks        map[string]chan struct{} // modul push -> sinyal "ada dokumen baru" (buffer 1)
}

func NewModuleScheduler(repo *repository.PostgresRepository, syncSvc *SyncService, fin *FinanceService) *ModuleScheduler {
	defs := ModuleDefs()
	by := map[string]ModuleDef{}
	types := map[string]string{}
	kicks := map[string]chan struct{}{}
	for _, d := range defs {
		by[d.Code] = d
		if d.Group == "push" && d.Realtime {
			kicks[d.Code] = make(chan struct{}, 1)
			for _, t := range d.DocTypes {
				types[strings.ToUpper(t)] = d.Code
			}
		}
	}
	sched := &ModuleScheduler{Repo: repo, Sync: syncSvc, Fin: fin, defs: defs, byCode: by, running: map[string]bool{},
		started: time.Now(), typeToModule: types, kicks: kicks}
	if syncSvc != nil {
		syncSvc.OnDocFinished = sched.notifyDownstream
	}
	return sched
}

// Migrate membuat tabel & baris default modul.
func (s *ModuleScheduler) Migrate(ctx context.Context) error {
	var defaults []repository.ModuleSchedule
	for _, d := range s.defs {
		m := repository.ModuleSchedule{
			Code:            d.Code,
			Mode:            d.DefaultMode,
			IntervalMinutes: d.DefaultInterval,
			ScheduleType:    ScheduleTypeInterval,
			IntervalValue:   d.DefaultInterval,
			IntervalUnit:    UnitMinutes,
			RunTime:         "00:00:00",
			BatchLimit:      d.DefaultBatch,
		}
		if d.Code == "MAXIMO_PULL" && s.Repo != nil {
			// Nilai awal dari pengaturan lama "Auto Get Data from Maximo" (switch Panel + AUTO_PULL_ENABLED .env).
			active, limit := s.Repo.IsAutoPullActive(ctx)
			if !schedulerDefaultManual() {
				m.Mode = modeOf(active)
			}
			if strings.TrimSpace(os.Getenv("PULL_BATCH_LIMIT")) == "" && limit > 0 {
				m.BatchLimit = limit
			}
		}
		defaults = append(defaults, m)
	}
	if err := s.Repo.EnsureModuleSchedules(ctx, defaults); err != nil {
		return err
	}
	if s.Repo != nil && s.Repo.Pool != nil {
		_, _ = s.Repo.Pool.Exec(ctx, `DELETE FROM integration_module_schedules WHERE code = 'INVENTORY_JOURNAL'`)
	}
	return nil
}

// pushModuleTypes mengembalikan seluruh tipe dokumen yang dimiliki modul push (huruf besar).
func (s *ModuleScheduler) pushModuleTypes() []string {
	var out []string
	for _, d := range s.defs {
		for _, t := range d.DocTypes {
			out = append(out, strings.ToUpper(t))
		}
	}
	return out
}

func (s *ModuleScheduler) tryLock(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[code] {
		return false
	}
	s.running[code] = true
	return true
}

func (s *ModuleScheduler) unlock(code string) {
	s.mu.Lock()
	delete(s.running, code)
	s.mu.Unlock()
}

func (s *ModuleScheduler) isRunning(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[code]
}

// nextRun: hitung waktu eksekusi berikutnya untuk modul mode AUTO.
func (s *ModuleScheduler) nextRun(m repository.ModuleSchedule) *time.Time {
	return ComputeNextRun(m, s.started, time.Now())
}

// List mengembalikan status semua modul untuk Panel.
func (s *ModuleScheduler) List(ctx context.Context) ([]ModuleStatus, error) {
	settings, err := s.Repo.ListModuleSchedules(ctx)
	if err != nil {
		return nil, err
	}
	pending := map[string]int{}
	if s.Repo.Pool != nil {
		rows, err := s.Repo.Pool.Query(ctx, `
			SELECT UPPER(doc_type), COUNT(*) FROM documents
			WHERE is_sent = FALSE AND (status = 'pending' OR (status = 'error_conn' AND retry_count < 5) OR status = 'skipped')
			GROUP BY 1`)
		if err == nil {
			for rows.Next() {
				var t string
				var n int
				if rows.Scan(&t, &n) == nil {
					pending[t] = n
				}
			}
			rows.Close()
		}
	}
	out := make([]ModuleStatus, 0, len(s.defs))
	for _, d := range s.defs {
		m, ok := settings[d.Code]
		if !ok {
			m = repository.ModuleSchedule{
				Code:            d.Code,
				Mode:            d.DefaultMode,
				IntervalMinutes: d.DefaultInterval,
				ScheduleType:    ScheduleTypeInterval,
				IntervalValue:   d.DefaultInterval,
				IntervalUnit:    UnitMinutes,
				RunTime:         "00:00:00",
			}
		}
		st := ModuleStatus{ModuleDef: d, ModuleSchedule: m, Running: s.isRunning(d.Code), NextRunAt: s.nextRun(m)}
		for _, t := range d.DocTypes {
			st.Pending += pending[strings.ToUpper(t)]
		}
		out = append(out, st)
	}
	return out, nil
}

// ModuleName mengembalikan nama tampilan modul (atau kodenya bila tidak dikenal).
func (s *ModuleScheduler) ModuleName(code string) string {
	if d, ok := s.byCode[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return d.Name
	}
	return code
}

// UpdateScheduleRequest menampung pengaturan jadwal dinamis dari Panel / API.
type UpdateScheduleRequest struct {
	Mode            string
	IntervalMinutes int
	ScheduleType    string
	IntervalValue   int
	IntervalUnit    string
	RunTime         string
	WeeklyDays      string
	MonthlyDays     string
	CronExpr        string
	BatchLimit      int
	UpdatedBy       string
}

// Update mengubah mode/interval (dan batas record untuk modul ber-batch; 0 = tidak diubah) satu modul (kompatibel API lama).
func (s *ModuleScheduler) Update(ctx context.Context, code, mode string, interval, batch int, by string) (repository.ModuleSchedule, error) {
	return s.UpdateSchedule(ctx, code, UpdateScheduleRequest{
		Mode:            mode,
		IntervalMinutes: interval,
		ScheduleType:    ScheduleTypeInterval,
		IntervalValue:   interval,
		IntervalUnit:    UnitMinutes,
		BatchLimit:      batch,
		UpdatedBy:       by,
	})
}

// UpdateSchedule mengubah mode, jadwal dinamis & batas record (0 = tidak diubah) satu modul.
func (s *ModuleScheduler) UpdateSchedule(ctx context.Context, code string, req UpdateScheduleRequest) (repository.ModuleSchedule, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	def, ok := s.byCode[code]
	if !ok {
		return repository.ModuleSchedule{}, repository.ErrNotFound
	}
	mode := strings.ToUpper(strings.TrimSpace(req.Mode))
	var errs []string
	switch {
	case mode != ModeAuto && mode != ModeManual && mode != ModeRealtime:
		errs = append(errs, "mode must be AUTO, MANUAL or REALTIME")
	case mode == ModeRealtime && !def.Realtime:
		errs = append(errs, fmt.Sprintf("%s does not support real-time mode (its source does not signal new data); use Auto or Manual", def.Name))
	case mode == ModeRealtime && def.Code == "MAXIMO_PULL" && !s.maximoReady():
		errs = append(errs, "real-time mode needs the Maximo SQL Server connection (SQL_CONN_STRING), which is not available")
	}
	batch := req.BatchLimit
	if !def.Batch {
		batch = 0
	} else if batch < 0 || batch > 1000 {
		errs = append(errs, "records per run must be 1–1000")
	}

	norm, schedErrs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		Code:            code,
		Mode:            mode,
		IntervalMinutes: req.IntervalMinutes,
		ScheduleType:    req.ScheduleType,
		IntervalValue:   req.IntervalValue,
		IntervalUnit:    req.IntervalUnit,
		RunTime:         req.RunTime,
		WeeklyDays:      req.WeeklyDays,
		MonthlyDays:     req.MonthlyDays,
		CronExpr:        req.CronExpr,
		BatchLimit:      batch,
		UpdatedBy:       req.UpdatedBy,
	})
	errs = append(errs, schedErrs...)
	if len(errs) > 0 {
		return repository.ModuleSchedule{}, &ValidationError{Messages: errs}
	}
	if s.Repo == nil || s.Repo.Pool == nil {
		return norm, fmt.Errorf("postgres pool not available")
	}
	m, err := s.Repo.UpdateModuleScheduleConfig(ctx, norm)
	if err == nil && mode == ModeRealtime {
		s.kick(code) // kirim antrean yang sudah ada sekarang juga
	}
	return m, err
}

// RunModuleOptions menyimpan parameter opsional eksekusi manual modul dari Panel / API.
type RunModuleOptions struct {
	TransIDs []int64
}

// ParseTransIDsInput mem-parsing daftar transid dari input string (pisah koma, titik koma, atau spasi).
func ParseTransIDsInput(raw string) ([]int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	seen := make(map[int64]bool, len(parts))
	out := make([]int64, 0, len(parts))
	for _, p := range parts {
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			return nil, &ValidationError{Messages: []string{fmt.Sprintf("transid tidak valid: %q (masukkan angka positif, pisah koma bila lebih dari satu)", p)}}
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func formatTransIDList(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

// RunNow menjalankan satu modul sekarang (dipicu dari Panel), terlepas dari mode-nya.
func (s *ModuleScheduler) RunNow(ctx context.Context, code, by string) (string, error) {
	return s.RunNowWithOptions(ctx, code, by, RunModuleOptions{})
}

// RunNowWithOptions menjalankan satu modul sekarang dengan parameter tambahan (mis. filter transid untuk MAXIMO_PULL).
func (s *ModuleScheduler) RunNowWithOptions(ctx context.Context, code, by string, opts RunModuleOptions) (string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	def, ok := s.byCode[code]
	if !ok {
		return "", repository.ErrNotFound
	}
	if len(opts.TransIDs) > 0 && code != "MAXIMO_PULL" {
		return "", &ValidationError{Messages: []string{"filter transid hanya didukung untuk modul Maximo queue (MAXIMO_PULL)"}}
	}
	if !s.tryLock(code) {
		return "", &ValidationError{Messages: []string{fmt.Sprintf("%s is already running; wait until it finishes", def.Name)}}
	}
	defer s.unlock(code)
	trigger := "MANUAL"
	if by != "" {
		if len(opts.TransIDs) > 0 {
			log.Printf("[SCHEDULER] Modul %s dijalankan manual oleh %s (transid filter: %s)", code, by, formatTransIDList(opts.TransIDs))
		} else {
			log.Printf("[SCHEDULER] Modul %s dijalankan manual oleh %s", code, by)
		}
	}
	return s.executeWithOptions(ctx, def, trigger, false, opts)
}

// execute menjalankan modul dan mencatat hasilnya. Pemanggil wajib sudah memegang lock modul.
// quietIfIdle: eksekusi yang tidak memproses apa pun ("0 ...") tidak dicatat sebagai "terakhir jalan"
// (dipakai pengecekan cadangan mode REALTIME agar hasil kirim real time terakhir tetap terlihat).
func (s *ModuleScheduler) execute(ctx context.Context, def ModuleDef, trigger string, quietIfIdle bool) (string, error) {
	return s.executeWithOptions(ctx, def, trigger, quietIfIdle, RunModuleOptions{})
}

func (s *ModuleScheduler) executeWithOptions(ctx context.Context, def ModuleDef, trigger string, quietIfIdle bool, opts RunModuleOptions) (string, error) {
	start := time.Now()
	msg, err := s.runWithOptions(ctx, def, opts)
	status := "OK"
	if err != nil {
		status = "ERROR"
		msg = err.Error()
	}
	if quietIfIdle && err == nil && strings.HasPrefix(msg, "0 ") {
		return msg, nil
	}
	if recErr := s.Repo.RecordModuleRun(context.Background(), def.Code, start, trigger, status, msg); recErr != nil {
		log.Printf("[WARN] [SCHEDULER] Simpan status modul %s gagal: %v", def.Code, recErr)
	}
	if err != nil {
		log.Printf("[SCHEDULER] Modul %s (%s) gagal: %v", def.Code, trigger, err)
	} else if msg != "" && !strings.HasPrefix(msg, "0 ") {
		log.Printf("[SCHEDULER] Modul %s (%s): %s", def.Code, trigger, msg)
	}
	return msg, err
}

func upperAll(in []string) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = strings.ToUpper(strings.TrimSpace(v))
	}
	return out
}

func syncMsg(r model.SyncResult) (string, error) {
	if r.Error != "" {
		return "", fmt.Errorf("%s", r.Error)
	}
	return fmt.Sprintf("%d record(s) saved (%d fetched, %d page(s))", r.Upserted, r.Fetched, r.Pages), nil
}

func (s *ModuleScheduler) maximoReady() bool {
	return s.Sync != nil && s.Sync.SQLRepo != nil && s.Sync.SQLRepo.DB != nil
}

// batchLimit membaca batas record modul dari pengaturan (minimal 1).
func (s *ModuleScheduler) batchLimit(ctx context.Context, def ModuleDef) int {
	n := def.DefaultBatch
	if s.Repo != nil && s.Repo.Pool != nil {
		if settings, err := s.Repo.ListModuleSchedules(ctx); err == nil && settings[def.Code].BatchLimit > 0 {
			n = settings[def.Code].BatchLimit
		}
	}
	if n < 1 {
		n = 1
	}
	return n
}

func (s *ModuleScheduler) run(ctx context.Context, def ModuleDef) (string, error) {
	return s.runWithOptions(ctx, def, RunModuleOptions{})
}

func (s *ModuleScheduler) runWithOptions(ctx context.Context, def ModuleDef, opts RunModuleOptions) (string, error) {
	if def.Group == "push" {
		if s.Sync == nil {
			return "", fmt.Errorf("push service is not ready")
		}
		total := 0
		for round := 0; round < 10; round++ { // maks. 200 dokumen per eksekusi
			n := s.Sync.PushDocumentsToSAPFiltered(ctx, upperAll(def.DocTypes), nil)
			total += n
			if n == 0 || ctx.Err() != nil {
				break
			}
		}
		return fmt.Sprintf("%d document(s) sent to SAP", total), nil
	}
	if def.Code == "MAXIMO_PULL" {
		if !s.maximoReady() {
			return "", fmt.Errorf("Maximo SQL Server is not available (SQL_CONN_STRING empty or mock)")
		}
		pulled, queued, err := s.Sync.PullDataFromSQLServerWithTransIDsResult(ctx, s.batchLimit(ctx, def), opts.TransIDs)
		if err != nil {
			return "", err
		}
		if len(opts.TransIDs) > 0 {
			return fmt.Sprintf("%d record(s) read from Maximo (transid filter: %s), %d document(s) queued", pulled, formatTransIDList(opts.TransIDs), queued), nil
		}
		return fmt.Sprintf("%d record(s) read from Maximo, %d document(s) queued", pulled, queued), nil
	}
	if s.Fin == nil {
		return "", fmt.Errorf("finance service is not ready")
	}
	switch def.Code {
	case "GL_PULL":
		return syncMsg(s.Fin.SyncGLLineItems(ctx, GLSyncOptions{}))
	case "PAYMENT_PULL":
		return syncMsg(s.Fin.SyncPaymentProposals(ctx, ""))
	case "ASSET_PULL":
		return syncMsg(s.Fin.SyncFixedAssets(ctx, ""))
	case "MAXIMO_EXPORT":
		res, err := s.Fin.ExportToMaximo(ctx, MaximoExportOptions{Limit: 100})
		if err != nil {
			return "", err
		}
		msg := fmt.Sprintf("%d written to Maximo, %d failed", res.Exported, res.Failed)
		if res.Failed > 0 && len(res.Errors) > 0 {
			return "", fmt.Errorf("%s: %s", msg, strings.Join(res.Errors, "; "))
		}
		return msg, nil
	}
	return "", fmt.Errorf("module %s has no runner", def.Code)
}

// Start menjalankan loop scheduler (cek tiap detik untuk mendukung interval detik/menit/jam/harian/mingguan/bulanan/cron) sampai ctx selesai.
// Dokumen yang tipenya tidak dimiliki modul mana pun dan fallback retry mode REALTIME tetap dicek tiap menit.
func (s *ModuleScheduler) Start(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()
	log.Printf("[WORKER] Scheduler dinamis per modul aktif (%d modul, cek tiap 1 detik, real time via notifikasi antrean). Atur jadwal di Panel > Scheduler.", len(s.defs))
	for _, d := range s.defs {
		if ch, ok := s.kicks[d.Code]; ok {
			go s.realtimeWorker(ctx, d, ch)
		}
	}
	go s.Repo.ListenDocumentQueue(ctx, s.Notify)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	poll := time.NewTicker(realtimePollEvery)
	defer poll.Stop()
	lastMinuteSweep := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			minuteDue := now.Sub(lastMinuteSweep) >= time.Minute
			if minuteDue {
				lastMinuteSweep = now
			}
			s.tick(ctx, now, minuteDue)
		case <-poll.C:
			s.realtimePoll(ctx)
		}
	}
}

// Notify dipanggil saat dokumen bertipe docType masuk antrean; membangunkan modul push pemiliknya.
func (s *ModuleScheduler) Notify(docType string) {
	if code, ok := s.typeToModule[strings.ToUpper(strings.TrimSpace(docType))]; ok {
		s.kick(code)
	}
}

// notifyDownstream membangunkan modul hilir begitu dokumen hulu selesai (Vendor & Item -> PO -> GRN -> GI / Stock Adj).
func (s *ModuleScheduler) notifyDownstream(docType string) {
	switch strings.ToUpper(strings.TrimSpace(docType)) {
	case "AXVENDOR", "VENDOR", "COMPANIES", "BP":
		s.kick("PUSH_PO")
	case "ITEM", "AXITEM", "PRODUCT":
		s.kick("PUSH_PO")
		s.kick("PUSH_JOURNAL")
	case "PO", "AXMXPO", "PO_CHANGE", "PO_CHANGE_SEQUENTIAL":
		s.kick("PUSH_GRN")
	case "GRN", "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT":
		s.kick("PUSH_GRN")
		s.kick("PUSH_JOURNAL")
	}
}

func (s *ModuleScheduler) kick(code string) {
	if ch, ok := s.kicks[code]; ok {
		select {
		case ch <- struct{}{}:
		default: // sudah ada sinyal menunggu; dokumen ini ikut terkirim di eksekusi itu
		}
	}
}

func (s *ModuleScheduler) modeOf(ctx context.Context, code string) string {
	settings, err := s.Repo.ListModuleSchedules(ctx)
	if err != nil {
		return ""
	}
	return settings[code].Mode
}

// realtimeWorker mengirim antrean modul push begitu ada sinyal dokumen baru, bila modul ber-mode REALTIME.
// Sinyal yang datang saat modul sedang berjalan tersimpan (buffer 1) sehingga dokumen susulan ikut terkirim.
func (s *ModuleScheduler) realtimeWorker(ctx context.Context, def ModuleDef, kick <-chan struct{}) {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
		}
		if !wait(realtimeDebounce) {
			return
		}
		if s.modeOf(ctx, def.Code) != ModeRealtime {
			continue
		}
		for !s.tryLock(def.Code) { // sedang dijalankan (manual / cadangan): tunggu selesai
			if !wait(realtimeDebounce) {
				return
			}
		}
		_, _ = s.execute(ctx, def, ModeRealtime, false)
		s.unlock(def.Code)
	}
}

// realtimePoll membaca modul REALTIME yang sumbernya harus dibaca berkala (staging Maximo) tiap ±10 detik.
func (s *ModuleScheduler) realtimePoll(ctx context.Context) {
	if s.Repo == nil || s.Repo.Pool == nil {
		return
	}
	var due []ModuleDef
	for _, d := range s.defs {
		if d.Realtime && d.Group != "push" {
			due = append(due, d)
		}
	}
	if len(due) == 0 {
		return
	}
	settings, err := s.Repo.ListModuleSchedules(ctx)
	if err != nil {
		return
	}
	for _, d := range due {
		if settings[d.Code].Mode != ModeRealtime || !s.tryLock(d.Code) {
			continue
		}
		go func(def ModuleDef) {
			defer s.unlock(def.Code)
			_, _ = s.execute(ctx, def, ModeRealtime, false)
		}(d)
	}
}

func (s *ModuleScheduler) tick(ctx context.Context, now time.Time, minuteDue bool) {
	if s.Repo == nil || s.Repo.Pool == nil {
		return
	}
	settings, err := s.Repo.ListModuleSchedules(ctx)
	if err != nil {
		log.Printf("[WARN] [SCHEDULER] Baca pengaturan modul gagal: %v", err)
		return
	}
	for _, d := range s.defs {
		m, ok := settings[d.Code]
		if !ok {
			continue
		}
		quiet := false
		switch {
		case m.Mode == ModeAuto:
			next := ComputeNextRun(m, s.started, now)
			if next == nil || now.Before(*next) {
				continue
			}
		case minuteDue && m.Mode == ModeRealtime && d.Group == "push":
			// Cadangan tiap menit: kirim ulang yang gagal koneksi (error_conn) / skipped dan yang terlewat notifikasi.
			quiet = true
		default:
			continue
		}
		if !s.tryLock(d.Code) {
			continue
		}
		go func(def ModuleDef, quiet bool) {
			defer s.unlock(def.Code)
			_, _ = s.execute(ctx, def, ModeAuto, quiet)
		}(d, quiet)
	}
	// Tipe dokumen di luar modul (mis. tipe baru) tetap dikirim otomatis tiap menit.
	if minuteDue && s.Sync != nil && s.tryLock("_OTHER_PUSH") {
		go func() {
			defer s.unlock("_OTHER_PUSH")
			if n := s.Sync.PushDocumentsToSAPFiltered(ctx, nil, s.pushModuleTypes()); n > 0 {
				log.Printf("[SCHEDULER] %d dokumen (tipe di luar modul) terkirim ke SAP.", n)
			}
		}()
	}
}
