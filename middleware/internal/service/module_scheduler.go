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

// ModuleDefs mengembalikan daftar modul (urutan tampilan). Nilai default diambil dari env lama.
func ModuleDefs() []ModuleDef {
	finPull := modeOf(envBool("FIN_PULL_ENABLED", true))
	finPullEvery := envInt("FIN_PULL_INTERVAL_MINUTES", 60)
	defs := []ModuleDef{
		// Maximo -> Middleware (ambil data sumber)
		{Code: "MAXIMO_PULL", Name: "Tarik antrean Maximo", Direction: "Maximo → Middleware", Group: "source",
			Description: "Tarik antrean mxout_inter_trans (PO, item, vendor, receipt) dari SQL Server Maximo lalu masukkan ke antrean kirim",
			Batch:       true, DefaultMode: modeOf(envBool("AUTO_PULL_ENABLED", true)), DefaultInterval: envInt("PULL_INTERVAL_MINUTES", 3),
			DefaultBatch: envInt("PULL_BATCH_LIMIT", 1)},
		{Code: "INVENTORY_JOURNAL", Name: "Baca GI & Stock Adj Maximo", RICEF: "RICEF 2", Direction: "Maximo → Middleware", Group: "source",
			Description: "Baca staging [axinvissue]/[axinvtrans] lalu antre jurnal (dikirim oleh modul Jurnal Inventory)",
			DefaultMode: modeOf(envBool("FIN_INV_PULL_ENABLED", false)), DefaultInterval: envInt("FIN_INV_PULL_INTERVAL_MINUTES", 15)},

		// Middleware -> SAP (kirim antrean dokumen)
		{Code: "PUSH_PO", Name: "Purchase Order", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim PO & perubahan PO ke SAP", DocTypes: []string{"PO", "AXMXPO", "PR", "PO_CHANGE", "PO_CHANGE_SEQUENTIAL"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_GRN", Name: "Goods Receipt", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim GRN / service receipt / pembatalan GR ke SAP",
			DocTypes:    []string{"GRN", "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_PRODUCT", Name: "Product / Item", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim master material ke SAP", DocTypes: []string{"PRODUCT", "ITEM", "AXITEM"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_BP", Name: "Business Partner", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim vendor (BP) ke SAP", DocTypes: []string{"BP", "AXVENDOR", "VENDOR", "COMPANIES"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_BUDGET", Name: "Budget", RICEF: "RICEF 1", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim penambahan/transfer budget ke SAP", DocTypes: []string{"BUDGET", "AXMXBUDGET"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_JOURNAL", Name: "Jurnal Inventory", RICEF: "RICEF 2", Direction: "Maximo → SAP", Group: "push",
			Description: "Kirim jurnal goods issue & stock adjustment ke SAP", DocTypes: []string{"JOURNAL_GI", "JOURNAL_ADJ"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_KMK", Name: "Kurs KMK", RICEF: "RICEF 6", Direction: "Middleware → SAP", Group: "push",
			Description: "Kirim kurs KMK (bulk $batch) ke SAP", DocTypes: []string{"EXCHANGE_RATE"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_REIMBURSEMENT", Name: "Reimbursement", RICEF: "RICEF 7", Direction: "Middleware → SAP", Group: "push",
			Description: "Kirim supplier invoice reimbursement ke SAP", DocTypes: []string{"SUPPLIER_INVOICE"},
			DefaultMode: ModeAuto, DefaultInterval: 1},
		{Code: "PUSH_ASSET_ACQ", Name: "Perolehan Aset", RICEF: "RICEF 8", Direction: "Middleware → SAP", Group: "push",
			Description: "Kirim perolehan aset (setelah approve) ke SAP", DocTypes: []string{"ASSET_ACQ"},
			DefaultMode: ModeAuto, DefaultInterval: 1},

		// SAP -> Middleware
		{Code: "GL_PULL", Name: "Tarik G/L Line Item", RICEF: "RICEF 3/4", Direction: "SAP → Middleware", Group: "pull",
			Description: "Tarik GLAccountLineItem untuk tipe dokumen aktif di Master Tipe Dokumen G/L",
			DefaultMode: finPull, DefaultInterval: finPullEvery},
		{Code: "PAYMENT_PULL", Name: "Tarik Payment Proposal", RICEF: "RICEF 5", Direction: "SAP → Middleware", Group: "pull",
			Description: "Tarik payment proposal dari SAP", DefaultMode: finPull, DefaultInterval: finPullEvery},
		{Code: "ASSET_PULL", Name: "Tarik Fixed Asset", RICEF: "RICEF 9", Direction: "SAP → Middleware", Group: "pull",
			Description: "Tarik master aset tetap dari SAP", DefaultMode: finPull, DefaultInterval: finPullEvery},

		// Middleware -> Maximo
		{Code: "MAXIMO_EXPORT", Name: "Kirim G/L ke Maximo", RICEF: "RICEF 3/4", Direction: "Middleware → Maximo", Group: "export",
			Description: "Tulis G/L line item (tipe dokumen yang dicentang Ke Maximo) ke mxinvoice Maximo",
			DefaultMode: modeOf(envBool("FIN_MAXIMO_EXPORT_ENABLED", false)), DefaultInterval: finPullEvery},
	}
	// Real time: semua modul kirim (dipicu notifikasi antrean dokumen) dan ambil data Maximo (dibaca ±10 detik).
	// Tarik dari SAP & kirim ke Maximo tidak didukung karena sumbernya tidak memberi tahu bila ada data baru.
	for i := range defs {
		defs[i].Realtime = defs[i].Group == "push" || defs[i].Group == "source"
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
	return &ModuleScheduler{Repo: repo, Sync: syncSvc, Fin: fin, defs: defs, byCode: by, running: map[string]bool{},
		started: time.Now(), typeToModule: types, kicks: kicks}
}

// Migrate membuat tabel & baris default modul.
func (s *ModuleScheduler) Migrate(ctx context.Context) error {
	var defaults []repository.ModuleSchedule
	for _, d := range s.defs {
		m := repository.ModuleSchedule{Code: d.Code, Mode: d.DefaultMode, IntervalMinutes: d.DefaultInterval, BatchLimit: d.DefaultBatch}
		if d.Code == "MAXIMO_PULL" && s.Repo != nil {
			// Nilai awal dari pengaturan lama "Auto Get Data from Maximo" (switch Panel + AUTO_PULL_ENABLED .env).
			active, limit := s.Repo.IsAutoPullActive(ctx)
			m.Mode = modeOf(active)
			if strings.TrimSpace(os.Getenv("PULL_BATCH_LIMIT")) == "" && limit > 0 {
				m.BatchLimit = limit
			}
		}
		defaults = append(defaults, m)
	}
	return s.Repo.EnsureModuleSchedules(ctx, defaults)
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

// nextRun: AUTO = terakhir jalan (atau waktu Engine start) + interval.
func (s *ModuleScheduler) nextRun(m repository.ModuleSchedule) *time.Time {
	if m.Mode != ModeAuto {
		return nil
	}
	base := s.started
	if m.LastRunAt != nil && m.LastRunAt.After(base) {
		base = *m.LastRunAt
	}
	t := base.Add(time.Duration(m.IntervalMinutes) * time.Minute)
	return &t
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
			m = repository.ModuleSchedule{Code: d.Code, Mode: d.DefaultMode, IntervalMinutes: d.DefaultInterval}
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

// Update mengubah mode/interval (dan batas record untuk modul ber-batch; 0 = tidak diubah) satu modul.
func (s *ModuleScheduler) Update(ctx context.Context, code, mode string, interval, batch int, by string) (repository.ModuleSchedule, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if _, ok := s.byCode[code]; !ok {
		return repository.ModuleSchedule{}, repository.ErrNotFound
	}
	def := s.byCode[code]
	mode = strings.ToUpper(strings.TrimSpace(mode))
	var errs []string
	switch {
	case mode != ModeAuto && mode != ModeManual && mode != ModeRealtime:
		errs = append(errs, "mode wajib AUTO (otomatis), MANUAL, atau REALTIME (real time)")
	case mode == ModeRealtime && !def.Realtime:
		errs = append(errs, fmt.Sprintf("modul %s tidak mendukung mode real time (sumber datanya tidak memberi tahu bila ada data baru); pakai Otomatis atau Manual", def.Name))
	case mode == ModeRealtime && def.Code == "INVENTORY_JOURNAL" && (s.Fin == nil || s.Fin.InventoryReader == nil):
		errs = append(errs, "mode real time butuh koneksi SQL Server Maximo (SQL_CONN_STRING), saat ini tidak tersedia")
	case mode == ModeRealtime && def.Code == "MAXIMO_PULL" && !s.maximoReady():
		errs = append(errs, "mode real time butuh koneksi SQL Server Maximo (SQL_CONN_STRING), saat ini tidak tersedia")
	}
	if !def.Batch {
		batch = 0
	} else if batch < 0 || batch > 1000 {
		errs = append(errs, "batas record per tarikan wajib 1 - 1000")
	}
	if interval < 1 || interval > 10080 {
		errs = append(errs, "interval wajib 1 - 10080 menit (maks. 7 hari)")
	}
	if len(errs) > 0 {
		return repository.ModuleSchedule{}, &ValidationError{Messages: errs}
	}
	m, err := s.Repo.UpdateModuleSchedule(ctx, code, mode, interval, batch, by)
	if err == nil && mode == ModeRealtime {
		s.kick(code) // kirim antrean yang sudah ada sekarang juga
	}
	return m, err
}

// RunNow menjalankan satu modul sekarang (dipicu dari Panel), terlepas dari mode-nya.
func (s *ModuleScheduler) RunNow(ctx context.Context, code, by string) (string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	def, ok := s.byCode[code]
	if !ok {
		return "", repository.ErrNotFound
	}
	if !s.tryLock(code) {
		return "", &ValidationError{Messages: []string{fmt.Sprintf("modul %s sedang berjalan, tunggu sampai selesai", def.Name)}}
	}
	defer s.unlock(code)
	trigger := "MANUAL"
	if by != "" {
		log.Printf("[SCHEDULER] Modul %s dijalankan manual oleh %s", code, by)
	}
	return s.execute(ctx, def, trigger, false)
}

// execute menjalankan modul dan mencatat hasilnya. Pemanggil wajib sudah memegang lock modul.
// quietIfIdle: eksekusi yang tidak memproses apa pun ("0 ...") tidak dicatat sebagai "terakhir jalan"
// (dipakai pengecekan cadangan mode REALTIME agar hasil kirim real time terakhir tetap terlihat).
func (s *ModuleScheduler) execute(ctx context.Context, def ModuleDef, trigger string, quietIfIdle bool) (string, error) {
	start := time.Now()
	msg, err := s.run(ctx, def)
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
	return fmt.Sprintf("%d record disimpan (%d diambil, %d halaman)", r.Upserted, r.Fetched, r.Pages), nil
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
	if def.Group == "push" {
		if s.Sync == nil {
			return "", fmt.Errorf("service push belum siap")
		}
		total := 0
		for round := 0; round < 10; round++ { // maks. 200 dokumen per eksekusi
			n := s.Sync.PushDocumentsToSAPFiltered(ctx, upperAll(def.DocTypes), nil)
			total += n
			if n == 0 || ctx.Err() != nil {
				break
			}
		}
		return fmt.Sprintf("%d dokumen terkirim ke SAP", total), nil
	}
	if def.Code == "MAXIMO_PULL" {
		if !s.maximoReady() {
			return "", fmt.Errorf("SQL Server Maximo tidak tersedia (SQL_CONN_STRING kosong / mock)")
		}
		pulled, queued := s.Sync.PullDataFromSQLServer(ctx, s.batchLimit(ctx, def))
		return fmt.Sprintf("%d record ditarik dari Maximo, %d dokumen masuk antrean", pulled, queued), nil
	}
	if s.Fin == nil {
		return "", fmt.Errorf("service finance belum siap")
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
		msg := fmt.Sprintf("%d sukses, %d gagal ditulis ke Maximo", res.Exported, res.Failed)
		if res.Failed > 0 && len(res.Errors) > 0 {
			return "", fmt.Errorf("%s: %s", msg, strings.Join(res.Errors, "; "))
		}
		return msg, nil
	case "INVENTORY_JOURNAL":
		if s.Fin.InventoryReader == nil {
			return "", fmt.Errorf("SQL Server Maximo tidak tersedia (SQL_CONN_STRING kosong / mock)")
		}
		lookback := envInt("FIN_INV_LOOKBACK_DAYS", 7)
		res := s.Fin.SyncInventoryJournals(ctx, s.Fin.InventoryReader, time.Now().AddDate(0, 0, -lookback), 500)
		msg := fmt.Sprintf("%d dibaca, %d diantre, %d dilewati, %d gagal", res.Fetched, res.Queued, res.Skipped, res.Failed)
		if res.Failed > 0 && len(res.Errors) > 0 {
			return "", fmt.Errorf("%s: %s", msg, strings.Join(res.Errors, "; "))
		}
		return msg, nil
	}
	return "", fmt.Errorf("modul %s belum punya eksekutor", def.Code)
}

// Start menjalankan loop scheduler (cek tiap menit) sampai ctx selesai.
// Dokumen yang tipenya tidak dimiliki modul mana pun tetap dikirim otomatis tiap menit seperti sebelumnya.
func (s *ModuleScheduler) Start(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()
	log.Printf("[WORKER] Scheduler per modul aktif (%d modul, cek tiap 1 menit, real time via notifikasi antrean). Atur mode di Panel > Scheduler.", len(s.defs))
	for _, d := range s.defs {
		if ch, ok := s.kicks[d.Code]; ok {
			go s.realtimeWorker(ctx, d, ch)
		}
	}
	go s.Repo.ListenDocumentQueue(ctx, s.Notify)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	poll := time.NewTicker(realtimePollEvery)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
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

func (s *ModuleScheduler) tick(ctx context.Context) {
	if s.Repo == nil || s.Repo.Pool == nil {
		return
	}
	settings, err := s.Repo.ListModuleSchedules(ctx)
	if err != nil {
		log.Printf("[WARN] [SCHEDULER] Baca pengaturan modul gagal: %v", err)
		return
	}
	now := time.Now()
	for _, d := range s.defs {
		m, ok := settings[d.Code]
		if !ok {
			continue
		}
		quiet := false
		switch {
		case m.Mode == ModeAuto:
			if next := s.nextRun(m); next == nil || now.Before(next.Add(-5*time.Second)) {
				continue
			}
		case m.Mode == ModeRealtime && d.Group == "push":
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
	// Tipe dokumen di luar modul (mis. tipe baru) tetap dikirim otomatis.
	if s.Sync != nil && s.tryLock("_OTHER_PUSH") {
		go func() {
			defer s.unlock("_OTHER_PUSH")
			if n := s.Sync.PushDocumentsToSAPFiltered(ctx, nil, s.pushModuleTypes()); n > 0 {
				log.Printf("[SCHEDULER] %d dokumen (tipe di luar modul) terkirim ke SAP.", n)
			}
		}()
	}
}
