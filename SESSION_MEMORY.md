# SESSION_MEMORY: BPI Middleware & Panel Integration

Dokumen ini adalah ringkasan status, arsitektur, progres implementasi terakhir, dan rencana kerja berikutnya untuk integrasi IBM Maximo ERP $\leftrightarrow$ SAP S/4HANA Grow.

---

## 1. Arsitektur & Spesifikasi Sistem

- **Middleware Core** (`middleware/` - Port `:8085`):
  - Ingestion API: Menampung data PO, GRN, Material/Item Master, Vendor BP, dan Invoice dari Maximo / DB Staging.
  - Transformation Layer: Mengonversi data Maximo ke format JSON payload SAP S/4HANA Grow (OData v2 & v4).
  - Validation Layer: Menjalankan pre-check (seperti pengecekan Material Document sebelum PATCH PO).
  - SAP Client Dispatcher: Menangani autentikasi Basic Auth, CSRF token fetch (`x-csrf-token: fetch`), chained calls (`A_ProductProcurement`), SOAP Journal Entry bulk create, dan dispatch ke SAP endpoint.
  - Storage: PostgreSQL `localhost:5432` (`bpi_middleware_db`, user: `postgres`).

- **Middleware Panel** (`middleware-panel/` - Port `:8091`):
  - Framework: Go Gin Engine + HTML Template (Tailwind & Bootstrap UI).
  - Fitur:
    - Tracking Data (Monitoring status kirim, payload viewer, JSON compare, retry mechanism).
    - Master Data Mapping:
      - UOM Mapping (Maximo $\leftrightarrow$ SAP standard unit).
      - Material Config (ITEMGROUPID $\rightarrow$ ValuationClass, StockType $\rightarrow$ ProductGroup, ItemType $\rightarrow$ ProductType).
      - Valuation Class & GL Mapping (DJ-MM-ENH-ZME003: S001-S011 $\rightarrow$ Inventory, GI, Stock Adj, Cost Center).
      - Recon Account & BP Grouping.
      - Exchange Rate.
    - Scheduler & System Configuration.
    - Audit Trail & User Access.

---

## 2. Kredensial & Endpoint SAP S/4HANA Grow

| Service | Protocol / Ver | Endpoint URL | User ID | Password |
|---|---|---|---|---|
| **Purchase Order (PO)** | OData v4 | `/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder` | `CU_SAP_COM_0053` | `PowerofOne@123456789` |
| **Material Doc / GRN / Return** | OData v2 | `/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/A_MaterialDocumentHeader` | `Y_BPI_CU_SAP_COM_0108` | `PowerofOne@123456789` |
| **Product / Material Master** | OData v2 | `/sap/opu/odata/sap/API_PRODUCT_SRV/A_Product` | `CU_SAP_COM_0009` | `PowerofOne@123456789` |
| **Product Procurement (Var PO Unit)** | OData v2 | `/sap/opu/odata/sap/API_PRODUCT_SRV/A_ProductProcurement` | `CU_SAP_COM_0009` | `PowerofOne@123456789` |
| **Business Partner / Vendor** | OData v2 | `/sap/opu/odata/sap/API_BUSINESS_PARTNER` | `CU_SAP_COM_0008` | `PowerofOne@123456789` |
| **G/L Account Line Items** | OData v2 | `/sap/opu/odata/sap/API_GLACCOUNTLINEITEM_SRV` | `Y_BPI_CU_SAP_COM_0303` | `PowerofOne@123456789` |
| **Manual Journal Entry** | SOAP 1.1 / 1.2 | `/sap/bc/srt/scs_ext/sap/journalentrycreaterequestconfi` | `CB9980000003` / env | (via Basic Auth) |

---

## 3. Progres Implementasi Terakhir

### A. Aturan Konversi Nomor PO (`ConvertMaximoPOToSAP`)
- **Prefix 45**: Hapus 1 digit angka `0` setelah `"45"` (contoh: `4500005678` $\rightarrow$ `450005678`).
- **Prefix 47**: Hapus 4 digit angka `0` setelah `"47"`, ganti `"-"` jadi `"0"`, dan jika digit setelah strip hanya 1 digit, tambahkan leading zero `"0"` (contoh: `4700000012-23` $\rightarrow$ `470012023`, `4700000123-1` $\rightarrow$ `470123001`).
- **Konsistensi Lintas Modul**:
  - Di **PO Header**: Field `PurchaseOrder` diisi nomor SAP hasil konversi, sedangkan nomor PO Maximo asli selalu dicatat di `SupplierRespSalesPersonName`.
  - Di **GRN Line Item**: Field `to_MaterialDocumentItem.PurchaseOrder` otomatis dikonversi dengan fungsi yang sama.

### B. Purchase Order (PO) Transformation (Type 1 – Type 4)
- **Tipe PO yang didukung**:
  1. *Type 1 (Normal PO)*: Standard PO (NB / ZPRC / ZCTR / ZBPI). Prefix `45*` $\rightarrow$ `ZPRC`, Prefix `47*` $\rightarrow$ `ZCTR`.
  2. *Type 2 (PO with Tax)*: Tax code terisi, memuat `_PurOrdPricingElement` dengan `DRG1` (tax percentage unit `%`) dan `PMP0` (unit cost). Item `NetPriceAmount` diambil dari `UnitCost`.
  3. *Type 3 (PO with Down Payment)*: Mengisi Header `DownPaymentType: "V"`, `DownPaymentPercentageOfTotAmt`, dan `DownPaymentDueDate`.
  4. *Type 4 (PO with Tax & Down Payment)*: Kombinasi Tax dan DP.
- **Aturan Pricing Element & Tax**:
  - Jika ada Tax (`TAXCODE1` terisi): Buat pricing element `DRG1` + `PMP0`, `NetPriceAmount` = `UnitCost`.
  - Jika **tidak ada Tax**: `_PurOrdPricingElement` di-omit (`nil`), `TaxCode` di-set `"V0"`, `NetPriceAmount` = `UnitCost`.
- **Text Formatting**: Text item dipotong $\le 40$ karakter untuk `PurchaseOrderItemText`, dan deskripsi lengkap disimpan di `_PurchaseOrderItemNote[].PlainLongText` (TextObjectType: `"F01"`).

### C. Validasi PO Change (PATCH PO)
- Sebelum mengirim update PO ke SAP via `PATCH`, middleware melakukan verifikasi pergerakan material di SAP:
  $$\text{Hasil} = \sum \text{Qty}(101) - \sum \text{Qty}(102) - \sum \text{Qty}(122)$$
- Jika $\text{Hasil} > 0$: PO diblokir untuk di-update, status diset `error_data` (GRN aktif).
- Jika $\text{Hasil} \le 0$ atau tidak ada dokumen GR: Perubahan PO diizinkan dan dikirim via `PATCH`.

### D. Item Master: Sanitasi Karakter & Chaining `A_ProductProcurement`
- **Sanitasi Item Code**: Karakter `&` pada `ITEMNUM` Maximo otomatis diubah menjadi `N` (contoh: `SP&001` $\rightarrow$ `SPN001`).
- **Variable PO Unit Chaining**: Setelah dokumen `A_Product` berhasil dibuat di SAP, jika terdapat `PurchaseOrderQuantityUnit`, middleware otomatis memicu sub-request ke `POST /A_ProductProcurement` dengan `VarblPurOrdUnitStatus = "1"` agar material dapat dipesan dengan satuan pembelian fleksibel di PO.

### E. GRN Dates & SiteID Mapping
- **Format Tanggal OData v2**: Field `DocumentDate` dan `PostingDate` dikirim dalam format `/Date(ms)/`.
- **Proteksi Backdate**: Jika `ActualDate` berada di masa lalu, `PostingDate` otomatis diset ke tanggal hari ini (`today`) untuk mencegah kegagalan posting period di SAP.
- **SiteID $\rightarrow$ Plant Mapping**: `JKT` dikonversi ke `1000`, `BTNG` ke `2000` (fallback `5110`).
- **InvtryMgmtReferenceDocument**: Pada return 122, referensi material document SAP diambil otomatis via nomor Maximo lookup.

### F. Vendor / Business Partner Mapping
- Pemecahan nama vendor `OrganizationBPName1..4` berbasis kata (word wrap) max 40 karakter per slot.
- Smart default fallback untuk Grouping dan Recon Account:
  - `01` $\rightarrow$ `Z001` / `211001`
  - `02` $\rightarrow$ `Z002` / `211003`
  - `03` $\rightarrow$ `Z003` / `211005`
  - `04` $\rightarrow$ `Z004` / `211006`

### G. Determinasi Akun G/L & Cost Center Jurnal Entry (DJ-MM-ENH-ZME003)
- **Matriks Pemetaan**: Tabel `valuation_class_gl_mappings` di PostgreSQL beserta in-memory fallback untuk 7 Valuation Class (`S001` - `S011`):
  - `S001` $\rightarrow$ Inventory `114001`, GI `512033`, Stock Adj `512033`, CC `71098`
  - `S002` $\rightarrow$ Inventory `114004`, GI `512030`, Stock Adj `512030`, CC `71099`
  - `S003` $\rightarrow$ Inventory `114009`, GI `512031`, Stock Adj `512031`, CC `71099`
  - `S004` $\rightarrow$ Inventory `114012`, GI `512032`, Stock Adj `512032`, CC `71099`
  - `S006` $\rightarrow$ Inventory `114006`, GI `512034`, Stock Adj `512034`, CC `71099`
  - `S009` $\rightarrow$ Inventory `114017`, GI `512028`, Stock Adj `512028`, CC `71099`
  - `S011` $\rightarrow$ Inventory `114016`, GI `512023`, Stock Adj `512023`, CC `71099`
- **OData Valuation Class Fetcher**: Method `GetProductValuationClass` di `sap_client.go` untuk query ke `/A_Product('<ItemNum>')/to_Valuation` jika belum ada di staging.
- **Engine Determinasi Otomatis** (`DetermineJournalEntryFromGIOrAdj`):
  - **Goods Issue**: DocType `WL`, Header `Goods Issue`, Baris 1 Inventory `H` (tanpa Cost Center), Baris 2 GI `S` (dengan Cost Center).
  - **Stock Adjustment Positif**: DocType `WA`, Header `Stock Adjustment`, Baris 1 Inventory `S` (tanpa Cost Center), Baris 2 Stock Adj `H` (dengan Cost Center).
  - **Stock Adjustment Negatif**: DocType `WA`, Header `Stock Adjustment`, Baris 1 Inventory `H` (tanpa Cost Center), Baris 2 Stock Adj `S` (dengan Cost Center).
  - **Kaidah Akuntansi**: Baris akun `Inventory Posting` **TIDAK PERNAH** ditempel Cost Center (invariant verified).
- **API Endpoints**:
  - `POST /api/v1/finance/goods-issue-adjustment`: Ingestion transaksi GI / Stock Adj Maximo, determinasi G/L otomatis, validasi pagu, dan antre SOAP.
  - `GET /api/v1/finance/valuation-class-mappings` & `POST ...`: Pengelolaan matriks mapping.

### E. Standardisasi Docker & Linux Deployment (Production Ready)
- **Multi-Stage Dockerfiles**:
  - `middleware/Dockerfile` & `middleware-panel/Dockerfile` menggunakan `golang:alpine` builder (kompatibel Go 1.24/1.25+ sesuai requirement dependensi `go-playground/validator/v10` & `golang.org/x/net`) dengan `CGO_ENABLED=0 GOOS=linux`.
  - Menggunakan `-mod=vendor` agar proses compile di server Linux tidak membutuhkan koneksi internet untuk download package (100% offline & fast build).
  - Runtime container minimal `alpine:3.20` dengan `ca-certificates` (wajib untuk TLS/HTTPS ke SAP S/4HANA Cloud), `tzdata` (Asia/Jakarta), dan `curl`.
  - Binary, templates (`templates/`), dan static assets (`static/`) disalin rapi ke runner container.
- **Docker Compose Stack** (`docker-compose.yml` & `docker.yml`):
  - Service `postgres:16-alpine` dengan healthcheck otomatis (`pg_isready`), volume persistent `bpi_postgres_data`.
  - Mounting otomatis inisialisasi schema: `./middleware/database/schema.sql` (`01_schema.sql`) dan `./middleware/internal/repository/migrations/finance.sql` (`02_finance.sql`) ke `/docker-entrypoint-initdb.d/`.
  - Penambahan file `.env.example` untuk memudahkan konfigurasi dinamis server (DB, SAP credentials, Maximo SQL Server host, port).
  - Penambahan `host.docker.internal:host-gateway` pada `extra_hosts` agar container dapat mengakses Maximo SQL Server yang berjalan di host.
- **Swagger Dynamic Host & CORS Fix**:
  - `middleware/internal/routes/router.go` ditambahkan middleware CORS (`Access-Control-Allow-Origin: *`, preflight OPTIONS support).
  - `docs.SwaggerInfo.Host = ""` dan Swagger spec diset dinamis (empty string) agar Swagger UI di browser laptop memanggil IP server (`192.168.214.210:8085`) bukan hardcoded `localhost:8085`.
  - Link Swagger di web panel (`sidebar.html` & `exchange_rates.html`) disesuaikan agar otomatis mengarah ke IP server yang sedang diakses.

### F. Enhancements Material Config & Master Data Vendor
- **Material Config Item Group**:
  - Menambahkan kolom finansial sesuai DJ-MM-ENH-ZME003 di tabel dan modal form `material_mapping.html`: `Inventory Posting (GL)`, `Goods Issue (GL)`, `Stock Adj (GL)`, dan `Cost Center`.
  - Menambahkan kolom tersebut pada model `MaterialConfigMapping` dan skema database `material_config_mappings`.
  - Menambahkan auto-fill preset untuk Valuation Class `S001`-`S011`.
- **Vendor Master Data (Outbound Master Data Vendor & Multiple Bank Accounts)**:
  - Memisahkan card Vendor dari menu `Finance Integration` Tab `Reimbursement` ke menu Master Data baru: `Vendor Master Data` (`/vendor-master`).
  - Menangani arsitektur **Multiple Bank Accounts** per vendor (1-to-N) dengan tabel relasi baru `vendor_bank_accounts` (FK ke `employee_vendor_mappings(vendor_code)` ON DELETE CASCADE).
  - Menampung **11 Field OData `to_BusinessPartnerBank`** sesuai mapping spesifikasi:
    1. `d:BankNumber` (Bank Key)
    2. `d:BankAccount` (Bank Account)
    3. `d:BankAccountHolderName` (Account Holder)
    4. `<d:BankIdentification>` (Bank ID)
    5. `<d:BankCountryKey>` (Bank Country)
    6. `<d:SWIFTCode>` (SWIFT Code)
    7. `<d:BankName>` (Bank Name)
    8. `<d:BankControlKey>` (Control Key)
    9. `<d:IBAN>` (IBAN)
    10. `<d:BankAccountReferenceText>` (Reference Details)
    11. `<d:BankAccountName>` (Account Name)
  - UI Web Panel `/vendor-master`:
    - **Tabel Utama Bersih & Rapi**: Menghapus `rowspan` yang rentan merusak layout/patah saat search & pagination. Tabel kembali ke 8 kolom proporsional: `No`, `Vendor Code`, `CIP / Non CIP`, `Email`, `Rekening Bank` (menampilkan ringkasan/badge jumlah rekening & bank utama), `Keterangan`, `Status`, dan `Aksi`.
    - **Modal Detail Rekening Bank (`#modalBankDetail`)**: Ketika tombol `Detail` diklik pada baris vendor, muncul modal pop-up `modal-xl` dengan header info vendor dan **tabel lengkap 11 kolom rekening bank** (Bank ID, Country, Bank Key, Account, SWIFT, Bank Name, Control Key, IBAN, Reference, Account Holder, Account Name) serta shortcut untuk langsung edit data.
    - **Modal Add/Edit Vendor**: Tetap mendukung input dan edit multi-rekening secara dinamis via repeater table `+ Tambah Rekening Bank`.
  - **Tombol Sync Data dari SAP (Manual Trigger)**: Disediakan tombol on-demand di header `/vendor-master` untuk menarik data langsung dari SAP OData `API_BUSINESS_PARTNER` (`A_BusinessPartnerAddress` $\rightarrow$ `to_EmailAddress` & `A_BusinessPartner` $\rightarrow$ `to_BusinessPartnerBank`) tanpa background scheduler otomatis, lengkap dengan feedback spinner dan toast notification. Sedia fallback sample mock vendors untuk lingkungan simulasi/testing.

### G. Finance RICEF (GL Line Item 3/4) Header & Detail Modal Table Redesign
- **Header Table 15 Kolom (Gambar 3)**:
  - Tampilan utama tab `GL Line Item (3/4)` di `/finance` diubah menampilkan 15 kolom dokumen akuntansi: `Company Code`, `Fiscal Year`, `Document Number`, `Transaction Currency`, `Fiscal Period`, `Posting Date`, `Document Date`, `Document Type`, `Document Header Text`, `Reference`, `Created By`, `Time Stamp SAP`, `Time Stamp Get in SAP`, `Flagging Send to Maximo`, `Time Stamp Send to Maximo`, dan tombol aksi `Detail SAP`.
  - Backend query PostgreSQL (`ListGLDocumentHeaders`) mengelompokkan data line item per dokumen akuntansi secara teragregasi.
- **Modal Line Item Detail 30 Kolom (Gambar 4)**:
  - Menggantikan tampilan *raw JSON code dump* (Gambar 2) dengan modal **Tabel Line Items** berisi **30 kolom penuh** sesuai Gambar 4:
    `Company Code`, `Fiscal Year`, `Document Number`, `Line Item`, `Company Code Currency`, `Global Currency`, `UOM`, `Quantity`, `Product`, `G/L Account`, `Cost Center`, `Profit Center`, `Functional Area`, `Amount in Transaction Currency`, `Amount in Company Code Currency`, `Amount in Global Currency`, `Debit/Credit Ind.` (Badge S/H), `Assignment`, `Reversing Document`, `Reversing Document Item`, `Text`, `Supplier`, `Customer`, `Financial Account Type`, `Special G/L Code`, `House Bank`, `Bank Account ID`, `Asset`, `Sub-number`, `WHT Code`.
  - Klik tombol `Detail SAP` langsung mengekstrak seluruh line item dokumen dari database / payload OData dan menampilkannya dalam modal tabel interaktif ber-badge debit/kredit.

### H. Centralized SAP Base URL & System Configuration Seeding
- **Sentralisasi Base URL SAP (`/sap-endpoints`)**:
  - Menambahkan card **Global SAP Base URL (Host Server)** di bagian atas halaman `/sap-endpoints`.
  - Admin dapat mengubah Base URL pusat (misal berpindah server ke `https://my446174-api.s4hana.cloud.sap` atau `MOCK`) dan dengan sekali klik tombol **"Terapkan ke Semua Layanan"**, seluruh 11 endpoint layanan SAP otomatis diperbarui sekaligus.
  - Modal form Tambah/Edit Layanan SAP otomatis menggunakan default Global Base URL, dilengkapi tombol pintas *"Gunakan Global Base URL"*.
  - Sinkronisasi dua arah: Perubahan `sap_base_url` di menu System (`/config`) otomatis menyelaraskan seluruh endpoint di `sap_endpoints`, dan sebaliknya.
- **Aktivasi & Seeding Menu System (`/config`)**:
  - Memperbaiki ketidaksesuaian nama tabel model GORM `app_config.go` (`configs`).
  - Menambahkan auto-seeding data default ke tabel `configs` saat aplikasi pertama kali start atau saat tabel masih kosong:
    1. `bot_base_url` (`http://localhost:8085/api/v1` - Ingestion engine / poller)
    2. `bpa_base_url` (`https://spa-api.eu10.process-automation.sap.biz` - SAP BPA Trigger API)
    3. `sap_base_url` (`https://my445160-api.s4hana.cloud.sap` - Host sentral SAP Cloud)
    4. `sap_username` (`CU_SAP_COM_0053` - Default Communication User)
    5. `sap_password` (`••••••••••••` - Default Communication Password)
    6. `erp_callback_url` (`http://host.docker.internal:1433/maximo/api/webhook/status` - Maximo webhook)
    7. `prefix_bot_mapping` (`{"45": "BPA_PO_NORMAL_TRIGGER", "47": "BPA_PO_CONTRACT_TRIGGER"}`)
    8. `doc_type_bot_mapping` (`{"NB": "WF_STANDARD_PO", "ZPRC": "WF_PROJECT_PO", "ZCTR": "WF_CONTRACT_PO"}`)
  - Seluruh section pada halaman `System` (Global Endpoints, SAP Direct Connection & ERP Callback, Prefix Bot Mapping) kini terisi lengkap dan dapat diedit secara realtime dari Web Panel tanpa perlu restart Docker.

---

### I. Penyelarasan Item / Product Master & Chained API `A_ProductProcurement`
1. **Aturan IssueUnit vs OrderUnit (Excel Mapping Row 6 & Gambar 1-3)**:
   - **Jika `IssueUnit == OrderUnit` (satuan sama, misal sama-sama `SET` atau `AU` atau `EA`)**:
     - `PurchaseOrderQuantityUnit` di-set `""` (BLANK di header payload `A_Product`).
     - `to_ProductUnitsOfMeasure` dikosongkan (`nil` / tidak dikirim) untuk mencegah SAP Error `M3/332`: *"The alternative unit of measure is the same as the base unit of measure"*.
     - Sub-request chained API `A_ProductProcurement` **tetap dikirimkan** dengan payload:
       ```json
       {
         "Product": "<ProductID>",
         "PurchaseOrderQuantityUnit": "",
         "VarblPurOrdUnitStatus": "1"
       }
       ```
   - **Jika `IssueUnit != OrderUnit` (satuan berbeda, misal `BaseUnit = "PC"`, `OrderUnit = "BAG"`)**:
     - `PurchaseOrderQuantityUnit` diisi dengan `poUnit` (dari `ORDERUNIT`).
     - `to_ProductUnitsOfMeasure` dikirim dengan rasio 1:1 (`AlternativeUnit = poUnit`, `BaseUnit = baseUnit`, `QuantityNumerator = "1"`, `QuantityDenominator = "1"`).
     - Sub-request chained API `A_ProductProcurement` **tetap dikirimkan** dengan payload:
       ```json
       {
         "Product": "<ProductID>",
         "PurchaseOrderQuantityUnit": "<OrderUnit>",
         "VarblPurOrdUnitStatus": "1"
       }
       ```
2. **Penyelarasan Field Lainnya**:
   - **Language Field**: Dikembalikan seperti semula dengan nilai default `"EN"` pada `to_Description.results[]`.
   - **Plant & Valuation Area**: Nilai default `PRODUCT_PLANTS` diselaraskan menjadi `"1000,2000"`. Auto-sync di `EnsureDefaultValues`, prioritas `SAP_PRODUCT_PLANTS` di `Default(ctx, key)`, dan query migrasi di `finance.sql` memastikan nilai legacy `5110,BTNG` otomatis digantikan dengan `1000,2000` tanpa perlu reset manual.
   - **PurchasingGroup di to_Plant**: Menambahkan field `"PurchasingGroup": "001"` (hardcode default `"001"` melalui `PRODUCT_PURCHASING_GROUP`) pada setiap baris item `to_Plant.results[]`.
   - **Description Length**: Batas panjang pemotongan deskripsi produk (`ProductDescription`) diset maksimal **40 karakter** (`truncateRunes(description, 40)`), sesuai batasan validasi ketat field `MAKTX` di SAP S/4HANA OData v2 (`API_PRODUCT_SRV/A_ProductDescription`) untuk mencegah error *"Property 'ProductDescription' has invalid value"*.
   - **Unit Testing**: Unit test `TestSyncService_ItemMaster_AmpersandToN` dan `TestSyncService_ItemMaster_SameUnit_PurchaseOrderQuantityUnit` diperbarui $\rightarrow$ 100% PASS.

### J. Perbaikan Persistensi SAP Integration & Global Base URL ke PostgreSQL (Anti-Reset)
1. **Penyebab Data Tereset**:
   - Pada `middleware-panel/main.go`, setiap aplikasi start atau restart (`matin program terus dinyalain lagi`), kode lama menjalankan `sapRepo.Save(...)` untuk PO, BP, PRODUCT, GRN, dan CANCEL_GR secara hardcoded tanpa pengecekan apakah data sudah ada.
   - Karena fungsi `Save()` melakukan `UPDATE` jika record ditemukan, seluruh perubahan Base URL, username, scenario ID, atau endpoint path yang sudah disimpan oleh user di Postgres langsung tertimpa kembali ke nilai default `https://my445160-api.s4hana.cloud.sap`.
2. **Implementasi Perbaikan**:
   - **Non-destructive Seeding (`SeedDefaults`)**:
     - Menambahkan method `SeedDefaults()` pada `sapEndpointRepo` yang memeriksa `count == 0` per `service_code`. Jika record sudah ada di database Postgres, sistem **TIDAK AKAN** menimpanya sehingga data custom user selalu aman dan persisten saat restart program.
     - Memperbarui seeding tabel `configs` di `main.go` per key agar key penting (`sap_base_url`, `bot_base_url`, dll) otomatis terisi jika belum ada tanpa menimpa konfigurasi yang sudah diubah user.
   - **Direct SQL Update & Upsert Persistensi**:
     - `UpdateGlobalBaseURL()` di `sap_endpoint_repo.go` kini menjalankan `UPDATE sap_endpoints SET base_url = ?, updated_at = NOW()` secara langsung pada database Postgres dan melakukan upsert ke tabel `configs` key `sap_base_url`.
     - `Save()` pada `sap_endpoint_repo.go` langsung mengeksekusi update berbasis `UPPER(service_code)` dengan mempertahankan password dan CSRF path jika input form kosong.
   - **Peningkatan UX UI Panel (`sap_endpoints.html`)**:
     - Menambahkan loading state (spinner & disable tombol submit) pada form simpan endpoint dan penerapan global base URL.
     - Menutup modal Bootstrap sebelum reload halaman agar transisi halus dan sinkron dengan Postgres.
   - **Unit Testing**:
     - Menambahkan test suite `TestHandleSaveEndpoint_Success` dan `TestHandleUpdateGlobalBaseURL_Success` di `middleware-panel/controllers/sap_endpoint_controller_test.go` $\rightarrow$ 100% PASS.

---

### K. RICEF 7: Reimbursement & Business Trip Supplier Invoice Integration
1. **Analisis Template Excel Talenta**:
   - **Template 1 (`Form_Template_Reimbursement_1008.xlsx`)**: Berisi klaim reimbursement karyawan (Medical Claim Inpatient/Outpatient, Glasses, dll). Kolom kunci: `Transaction Id`, `Employee ID`, `Full Name`, `Reimbursement Policy Name`, `Reimbursement Notes`, `Date`, `Approved Amount`, `Reimbursement Status` (`Approved`). Baris referensi/appendiks `BPI_CIP` di baris bawah dihentikan otomatis saat parsing (`break`).
   - **Template 2 (`Form_Template_Bussiness_Trip_BT1008.xlsx`)**: Berisi klaim perjalanan dinas bisnis. Kolom kunci: `Trip ID`, `Requested By` (format: `NAMA - KODE_VENDOR`, contoh: `BAMBANG WIDJAJANTO - 22019`), `Trip Type` (Domestic/International), `Destination`, `Approval Request Date`, `Approved Expense Amount`, `Status` (`Awaiting Disbursement`).
2. **Penyelarasan Staging Database PostgreSQL (`reimbursement_requests`)**:
   - Membuat tabel staging terpadu `reimbursement_requests` di PostgreSQL (`migrations/finance.sql` & `schema.sql`) untuk menampung kedua format file secara bersamaan.
   - Kolom kunci: `doc_category` (`REIMBURSEMENT` / `BUSINESS_TRIP`), `transaction_or_trip_id`, `employee_id`, `employee_name`, `policy_or_trip_type`, `benefit_or_destination`, `item_text`, `document_date`, `posting_date`, `gross_amount`, `currency`, `company_code`, `doc_type` (`ZB`), `payment_terms` (`Z014`), `gl_account`, `cost_center`, `tax_code`, `status`, `sap_invoice_number`, `sap_fiscal_year`, `message`.
3. **Normalisasi & Mapping JSON OData v2 SAP `A_SupplierInvoice`**:
   - **Header**: `CompanyCode: "1000"`, `AccountingDocumentType: "ZB"`, `PaymentTerms: "Z014"`, `SupplierInvoiceStatus: "A"`, `SupplierInvoiceIDByInvcgParty` & `InvoicingParty` (diisi `Employee ID` untuk Reimburse, atau Vendor ID hasil ekstraksi `Requested By` untuk BT), `InvoiceGrossAmount`, `DocumentHeaderText: TransactionID / TripID`, `TaxIsCalculatedAutomatically: false`.
   - **Line Item (`to_SupplierInvoiceItemGLAcct`)**: `DebitCreditCode: "S"`, `TaxCode: "V0"`, `GLAccount` (MainAccountId), `CostCenter` (BudgetCode), `SupplierInvoiceItemText` (Notes / Destination), `AssignmentReference` (Policy / Destination).
4. **Enrichment Frontend UI Web Panel (`finance.html`)**:
   - Memperkaya tabel `#tblInvoice` pada Tab Reimbursement dengan 11 kolom informatif: `Tipe`, `Ref / Trans ID`, `Karyawan / Vendor`, `Kebijakan / Trip`, `Keterangan / Tujuan`, `Tanggal`, `GL / Cost Center`, `Gross (IDR)`, `Status`, `No. SAP`, `Pesan / Info`.
5. **Kredensial & Pengujian Live API SAP S/4HANA**:
   - Service: `SUPPLIER_INVOICE`
   - Base URL: `https://my446666-api.s4hana.cloud.sap`
   - Endpoint Path: `/sap/opu/odata/sap/API_SUPPLIERINVOICE_PROCESS_SRV/A_SupplierInvoice`
   - User: `Y_BPI_CU_SAP_COM_0057` / `PowerofOne@123456789`
   - Testing handshake CSRF fetch & OData deep insert terkonfirmasi valid (`200 OK`).

### L. Fix Material Config AutoMigrate & Valuation Class Auto-Seed
1. **Root Cause Error SQLSTATE 42703**:
   - Error `column "inventory_posting_gl" of relation "material_config_mappings" does not exist` terjadi karena model `MaterialConfigMapping` belum didaftarkan pada `config.DB.AutoMigrate` di `middleware-panel/main.go`.
   - Akibatnya, 4 kolom financial (`inventory_posting_gl`, `goods_issue_gl`, `stock_adj_gl`, `cost_center`) belum terbentuk di PostgreSQL user saat panel pertama kali dijalankan.
2. **Perbaikan & Self-Healing Database**:
   - Mendaftarkan `&models.MaterialConfigMapping{}`, `&models.VendorMaster{}`, `&models.VendorBankAccount{}`, dan `&models.DefaultValue{}` ke `config.DB.AutoMigrate` di `middleware-panel/main.go`.
   - Menambahkan DDL auto-healing (`ALTER TABLE material_config_mappings ADD COLUMN IF NOT EXISTS ...`) dan auto-seed 7 Valuation Class (S001-S011) di `NewMaterialConfigMappingRepository` serta retry logic di `Save`.
   - Menambahkan skrip DDL & update migrasi idempotent di `middleware/internal/repository/migrations/finance.sql`.
3. **Verifikasi Data 7 Valuation Class (DJ-MM-ENH-ZME003)**:
   - Seluruh 7 Valuation Class (`S001`, `S002`, `S003`, `S004`, `S006`, `S009`, `S011`) telah lengkap dan cocok 100% dengan dokumen spesifikasi dan tabel user:
     - S001: Inventory 114001, GI 512033, Stock Adj 512033, CC 71098
     - S002: Inventory 114004, GI 512030, Stock Adj 512030, CC 71099
     - S003: Inventory 114009, GI 512031, Stock Adj 512031, CC 71099
     - S004: Inventory 114012, GI 512032, Stock Adj 512032, CC 71099
     - S006: Inventory 114006, GI 512034, Stock Adj 512034, CC 71099
     - S009: Inventory 114017, GI 512028, Stock Adj 512028, CC 71099
     - S011: Inventory 114016, GI 512023, Stock Adj 512023, CC 71099

### M. Pembaruan Spesifikasi Payload OData v4 Purchase Order (Catatan PO 1 - 8)
1. **PurchaseOrderType (Catatan 1)**:
   - Dihardcode menjadi `"ZBPI"`. Aturan lama yang mengubah prefix `45` ke `ZPRC` dan `47` ke `ZCTR` telah dinonaktifkan.
2. **CompanyCode (Catatan 2)**:
   - Dihardcode menjadi `"1000"` (default value `PO_COMPANY_CODE` diselaraskan ke `1000`).
3. **PurchasingOrganization (Catatan 3)**:
   - Dihardcode / default diset ke `"BPI"` (default value `PO_PURCHASING_ORG` diselaraskan ke `BPI`).
4. **Header Language (Catatan 4)**:
   - Field `Language` pada header `SAPGrowPOPayload` di-take out dari output JSON (menggunakan tag `json:"Language,omitempty"` dan dibiarkan kosong, sementara `Language: "EN"` pada catatan line item `_PurchaseOrderItemNote` tetap dipertahankan).
5. **Item Plant Mapping (Catatan 5)**:
   - Nilai Plant pada `_PurchaseOrderItem.Plant` otomatis dikonversi:
     - Jika `SITEID` = `"JKT"` $\rightarrow$ `"1000"`
     - Jika `SITEID` = `"BTNG"` $\rightarrow$ `"2000"`
     - Fallback default value `PO_DEFAULT_PLANT` diselaraskan ke `"1000"`.
6. **Deskripsi Item & Note (Catatan 6)**:
   - Membaca deskripsi dari `pol_desc_ld` (atau `DESCRIPTION` bila kosong, fallback `remark_ld`).
   - Perbaikan ekstraksi SQL Server (`extractPO` di `sqlserver.go`): Menambahkan kolom `pol_desc_ld` dan `remark_ld` ke dalam query `SELECT` dari tabel `axmxpo` dengan proteksi `COL_LENGTH`. Sebelumnya kolom ini belum disertakan dalam SELECT query sehingga pembacaan `pol_desc_ld` kosong dan jatuh ke fallback `itemnum`.
   - `_PurchaseOrderItem.PurchaseOrderItemText`: dipotong maksimal 40 karakter menggunakan `truncateRunes(fullDesc, 40)`.
   - `_PurchaseOrderItem._PurchaseOrderItemNote.PlainLongText`: menampung deskripsi lengkap (full desc) tanpa dipotong.
7. **Pricing Elements (Catatan 7)**:
   - Menghapus elemen `{ "ConditionType": "PMP0", "ConditionRateAmount": ... }` dari `_PurOrdPricingElement`.
   - Bila terdapat pajak (`TAXCODE1`), `_PurOrdPricingElement` kini **hanya** mengirimkan satu elemen pajak (`ConditionType: "DRG1"`, `ConditionRateRatioUnit: "%"`).
8. **CostCenter Account Assignment (Catatan 8)**:
   - `_PurchaseOrderItem._PurOrdAccountAssignment.CostCenter` diambil dari `BPIBUDGETCODE` (dengan fallback ke `BUDGETCODE` / `DEPARTMENT` / default cost center).
9. **Status Filter & Closed PO IsCompletelyDelivered**:
   - Filter status penarikan PO Maximo: hanya memproses `APPR` dan `CAN` (status `WAPPR`, dll di-skip).
   - PO Change filter: bila `revisionnum > 0`, status wajib `APPR`.
   - Field `_PurchaseOrderItem.IsCompletelyDelivered`: jika status Maximo adalah `CAN`, nilai diset `true`; selain itu diset `false`.

### N. Implementasi Chained Sequential PATCH PO (Seq 1 - Seq 6) & Status Handling (100% SELESAI)
- **Kondisi 1: PO Closed / Batal (Status = CAN)**:
  - Sesuai konfirmasi pengguna, middleware langsung menembak **Sequence 2** saja untuk setiap line item pada PO:
    `PATCH /PurchaseOrderItem(PurchaseOrder='{PO}',PurchaseOrderItem='{Item}')`
    dengan payload: `{ "IsCompletelyDelivered": true }`.
- **Kondisi 2: PO Change Normal (RevisionNum > 0 & Status APPR)**:
  - Sesuai konfirmasi pengguna, middleware mengeksekusi ke-6 Sequence secara berurutan dan berantai:
    1. Pre-check: `ValidatePOChange` (blokir jika sudah ada GRN di SAP).
    2. **Sequence 1 (Header)**: `PATCH /PurchaseOrder('{PurchaseOrder}')` (DocumentCurrency, DownPayment fields).
    3. Per line item:
       - **Sequence 2 (Item)**: `PATCH /PurchaseOrderItem(...)` (Material, ManufacturerMaterial, Plant, Currency, Description, UOM, Qty, `IsCompletelyDelivered: false`).
       - **Sequence 3 (Harga)**: Query OData GET untuk mengambil `PricingDocument`, lalu `PATCH /PurOrderItemPricingElement(...,PricingProcedureStep='080',...)` dengan `ConditionRateAmount: NetPriceAmount`.
       - **Sequence 4 (Pajak)**: Jika ada pajak (`DRG1`), `PATCH /PurOrderItemPricingElement(...,PricingProcedureStep='200',...)` dengan `ConditionRateAmount: TaxRate`.
       - **Sequence 5 (Note)**: `PATCH /PurchaseOrderItemNote(...)` dengan `PlainLongText` dari `pol_desc_ld`.
       - **Sequence 6 (Cost Center)**: `PATCH /PurchaseOrderAccountAssignment(...)` dengan `CostCenter` dari `BPIBUDGETCODE`.
- **File Implementasi**:
  - `middleware/internal/service/po_change.go`: Method `executePOChangePipeline`.
  - `middleware/internal/service/po_change_test.go`: Suite unit test (`TestExecutePOChangePipeline_CancelStatus_HitsSeq2Only` dan `TestExecutePOChangePipeline_NormalChange_HitsAllSequences`) $\rightarrow$ **PASS**.
  - `middleware/internal/service/sync_service.go`: Integrasi `executePOChangePipeline` di background processor `ProcessQueue`.
  - `middleware/internal/repository/sqlserver.go`: Penarikan PO memfilter status hanya `APPR` & `CAN`, revisi > 0 otomatis di-tag sebagai `PO_CHANGE`.

### K. Fix Query SQL Server Compatibility Data Type Text vs Varchar (`extractPO`)
- **Issue**: Error `mssql: The data types text and varchar are incompatible in the equal to operator` saat query detail transid di tabel `axmxpo`.
- **Root Cause**: Kolom `pol_desc_ld` dan `remark_ld` di SQL Server bertipe legacy `text`. Fungsi `NULLIF(pol_desc_ld, '')` membandingkan tipe data `text` dengan literal `varchar` `''` menggunakan operator `=`, yang ditolak oleh T-SQL engine.
- **Fix**: Membungkus kolom dengan `CONVERT(NVARCHAR(MAX), ...)` pada `extractPO` di `middleware/internal/repository/sqlserver.go`:
  ```sql
  ISNULL(NULLIF(CONVERT(NVARCHAR(MAX), pol_desc_ld), ''), ISNULL(CONVERT(NVARCHAR(MAX), remark_ld), ''))
  ```
- **Verifikasi**: `go test ./internal/repository/... ./internal/service/...` dan `go build ./...` $\rightarrow$ **PASS (100%)**.

### L. Fix Seq 3 PO Harga, Informasi Sequence Error, & Perapihan Tabel Modal Form View
- **Fix Seq 3 PO Change (`po_change.go`)**:
  - Masalah: Error 404 "Unspecified provider error" di Seq 3 terjadi karena query GET `PricingDocument` menggunakan URL mentah dengan spasi atau root entity yang salah, lalu jatuh ke dummy fallback `0000000001`.
  - Solusi: Mengimplementasikan `fetchPOItemPricingElements` yang menembak navigation property resmi OData v4:
    `/PurchaseOrderItem(PurchaseOrder='{po}',PurchaseOrderItem='{item}')/_PurOrdPricingElement`.
  - Mengambil nilai asli `PricingDocument`, `PricingDocumentItem`, `PricingProcedureStep`, dan `PricingProcedureCounter` dari array SAP, dan memetakan key tersebut ke PATCH URL Seq 3 & Seq 4.
- **Informasi Tahap Sequence di Web Panel (`dashboard.html`)**:
  - Di kolom `INFORMATION` tabel tracking, pesan error tidak lagi memotong prefix sequence.
  - Ditambahkan badge khusus berwarna merah (mis. `[Seq 3 Change PO Harga Item 12]`) serta alert khusus di modal View Detail.
- **Perapihan Tabel Modal Form View (`dashboard.html`)**:
  - Menghilangkan masalah teks bertumpuk/gepeng dengan menerapkan `width: max-content`, `overflow-x: auto`, serta lebar kolom adaptif (Deskripsi 320px, Qty 110px, Cost/Amount 140px, Budget Code 170px).
  - Kolom nomor urut `#` dibuat sticky dengan background solid dan border pemisah yang jelas.
- **Code Clean-up**:
  - Menghapus variabel tidak terpakai `taxcode := "V0"` di `sync_service.go` baris 366 (`declared and not used: taxcode`), karena tax code sudah dikelola oleh `noTaxCode` (dari config `PO_NO_TAX_CODE`).

### M. Sinkronisasi Base URL Sentral, PO Change Sequential Tracker, & Salin URL Target Error
- **Sinkronisasi Base URL Sentral**:
  - Masalah: Modal payload dan error log sempat menampilkan Base URL lama `my445160` alih-alih Base URL sentral aktif (`my446666` dari ENV / tabel `configs`).
  - Solusi:
    - Di `postgres.go`: Menambahkan `GetEffectiveGlobalBaseURL(ctx)` yang membaca Base URL dari tabel `configs`, fallback ke ENV `SAP_BASE_URL`, dan default ke `https://my446666-api.s4hana.cloud.sap`.
    - Di `dashboard_controller.go`: Menginjeksi `"GlobalBaseURL": globalBase` ke template Gin HTML.
    - Di `dashboard.html`: Mengganti semua hardcode Base URL lama dengan variable JavaScript `APP_GLOBAL_BASE_URL` yang tersinkronisasi langsung dari database/ENV.
- **PO Change Sequential Execution Tracker (Tab 2 Web Panel)**:
  - Khusus untuk dokumen `PO` dan `PO_CHANGE`, Tab 2 kini menyajikan komponen interaktif **PO Change Pipeline Execution Tracker**:
    - Kartu terpisah untuk ke-6 sequence (Seq 1 Header, Seq 2 Item, Seq 3 Harga, Seq 4 Tax, Seq 5 Note/Description, Seq 6 Cost Center).
    - Menampilkan Method (`PATCH`), Target URL OData v4 lengkap, dan status eksekusi nyata (`SUCCESS`, `FAILED`, atau `PENDING`).
    - Tombol **Salin URL** dan **Salin JSON** di tiap sequence untuk mempermudah testing langsung di Postman atau SAP API Explorer.
    - Accordion expand/collapse untuk melihat riwayat respons atau error detail per baris sequence.
- **Modal Error Detail Informatif dengan Target URL Copyable**:
  - Pada modal "Error Technical Detail", jika terjadi kegagalan sequence (mis. `Seq 3 Change PO Harga Item 12 gagal [PATCH https://my446666-api.s4hana.cloud.sap/...]`):
    - Ditampilkan card khusus di bagian paling atas yang memperjelas nama Sequence yang gagal.
    - Target URL endpoint SAP yang gagal diposting langsung dimunculkan dalam box khusus lengkap dengan badge method (`PATCH`) dan tombol **Salin URL**.
    - JSON error asli dari SAP Gateway tetap disajikan dengan rapi menggunakan syntax highlighting.
- **Laporan Audit Terstruktur & Eksekusi Seq 2 s/d 6 Per Line Number (`po_change.go`)**:
  - `executePOChangePipeline` mengeksekusi Sequence 1 (Change PO Header) satu kali di tingkat header dokumen, kemudian melakukan iterasi loop ke **seluruh line item** (`_PurchaseOrderItem`):
    - Untuk setiap item baris, Sequence 2 (Item), Sequence 3 (Harga), Sequence 4 (Tax jika ada), Sequence 5 (Note), dan Sequence 6 (Cost Center) dieksekusi secara berurutan dengan menyematkan nomor item baris tersebut (`LineItem: itemNum`).
    - Struct `POChangeSequenceAudit` kini memiliki field `line_item` yang mencatat baris item yang dieksekusi, serta `failed_line_item` di `POChangeExecutionReport` untuk pinpoint baris yang gagal.
    - Pada Web Panel (`dashboard.html`), dynamic preview sekarang mengiterasi seluruh line item dan menampilkan badge `Line <ItemNum>` pada setiap kartu sequence.
    - Ditambahkan suite test `TestExecutePOChangePipeline_MultipleLines_HitsSeq2To6PerLine` yang memverifikasi 11 PATCH calls (1 Header + 5 Calls Line 1 + 5 Calls Line 2) $\rightarrow$ **PASS**.

### N. Sinkronisasi Timeout Web Panel, PO Sequence Isolasi, Hardcode TaxCode V0, dan Rate Pajak (15PPN/11PPN/0)
- **Sinkronisasi Timeout Web Panel vs Middleware Engine (Gambar 1 & 2)**:
  - Masalah: Terminal mencatat posting PO Change sukses ke SAP (1m24s), namun Web Panel menampilkan error `Client.Timeout exceeded while awaiting headers` dan menimpa dokumen menjadi `error_conn`.
  - Penyebab: `http.Client` di `middleware-panel/services/sync_service.go` diset timeout kaku `30 * time.Second`. Karena PO Change multi-line memakan 61 HTTP request berurutan ke SAP Cloud (1m24s), panel memutus koneksi di detik ke-30 dan menimpa dokumen menjadi error sebelum engine selesai.
  - Solusi:
    - Di `middleware-panel/services/sync_service.go`: Naikkan timeout client menjadi `10 * time.Minute`.
    - Di `middleware-panel/controllers/dashboard_controller.go`: Pada `HandleTriggerPush`, gunakan timeout client `10 * time.Minute`.
    - Di `middleware/internal/controller/web_controller.go`: Pada `TriggerPush`, bungkus pemanggilan `PushDocumentsToSAP` dengan `context.WithTimeout(context.Background(), 15*time.Minute)` sehingga proses posting ke SAP dan update sukses ke PostgreSQL tidak pernah terbatalkan jika HTTP connection client terputus di tengah jalan.
- **Isolasi Sequence Pipeline Tracker Hanya untuk PO Change (Gambar 3)**:
  - Masalah: Membuka modal OData JSON pada dokumen `PO` biasa memunculkan komponen `PO Change Sequence Pipeline Tracker`.
  - Solusi: Di `middleware-panel/templates/dashboard.html`, ubah logika pengecekan menjadi `docType === 'PO_CHANGE' || (respJson && respJson.includes('PO_CHANGE_SEQUENTIAL'))`. Untuk `PO` biasa, pipeline tracker otomatis disembunyikan.
- **Ekstraksi Tarif Pajak & Hardcode TaxCode "V0" (Gambar 4 & 5)**:
  - Masalah: Nilai `ConditionRateAmount` selalu bernilai 11 meskipun di database berisi `15PPN`, serta jika database kosong belum dibuat 0.
  - Penyebab: Fungsi `parseTaxRateOr` sebelumnya hanya memotong prefix `PPN`, sehingga string `15PPN` (suffix `PPN`) gagal di-parse oleh `strconv.ParseFloat` dan jatuh ke default 11.
  - Solusi:
    - Di `middleware/internal/service/sync_service.go`: Gunakan regex `[0-9]+(\.[0-9]+)?` untuk mengekstrak angka tarif dari string format apapun (`15PPN` $\rightarrow$ 15, `11PPN` $\rightarrow$ 11, `PPN11` $\rightarrow$ 11).
    - Jika `TAXCODE1` kosong atau NULL di database, `ConditionRateAmount` otomatis dibuat `0`.
    - `_PurchaseOrderItem.TaxCode` SELALU di-hardcode `"V0"` untuk seluruh line item (baik ada DRG1 maupun tidak).
    - Di `middleware/internal/service/po_change.go`: Sequence 4 (Change PO Tax) kini selalu dijalankan per line item dengan nilai `ConditionRateAmount` yang sesuai (15, 11, atau 0).
- **Status & Rekap Implementasi GRN (Goods Receipt Notes)**:
  - Modul GRN sudah diimplementasikan penuh di `middleware/internal/service/sync_service.go` (`transformGRN`) dan didukung ingestion dari SQL Server `dbo.axreceipt` / `MATRECTRANS`.
  - Nomor PO pada GRN sudah terhubung dengan aturan format baru melalui `ConvertMaximoPOToSAP(poNum)`.
  - Integrasi dengan menu **Close Period** (`Configuration > Close Period`) sudah aktif: jika transaksi GRN berada di periode tertutup, `PostingDate` otomatis digeser ke tanggal 1 bulan terbuka berikutnya, sementara `DocumentDate` tetap mempertahankan tanggal asli transaksi.

- **Fix Tombol Salin URL di Web Panel (OData Single Quote Conflict)**:
  - Masalah: Tombol "Salin URL" pada kartu sequence PO Change dan modal Error Detail tidak berfungsi saat diklik.
  - Penyebab: URL OData v4 SAP mengandung tanda kutip tunggal `'` (misal `/PurchaseOrder('450015355')` atau `PurchaseOrderItem(PurchaseOrder='...',PurchaseOrderItem='...')`). Ketika di-pass ke inline attribute `onclick="copyEndpointText('${seq.url}', this)"`, browser mem-parse tanda kutip tersebut sehingga memicu `SyntaxError: missing ) after argument list` di console JavaScript browser.
  - Solusi:
    - Di `dashboard.html`: Simpan URL ke atribut data `data-copy-url="${escapeHtml(seq.url)}"` dan gunakan handler `copyFromDataAttr(this)` yang membaca string murni tanpa evaluasi JavaScript.
    - Fungsi `copyTextUniversal` dilengkapi mekanisme clipboard API modern serta fallback universal `textarea` + `document.execCommand('copy')` (berfungsi di HTTP lokal/non-HTTPS) dan prompt fallback jika izin clipboard diblokir.
    - Menambahkan visual feedback badge hijau `Tersalin!` selama 2 detik saat URL berhasil disalin.

### O. Dynamic Key Matching Seq 3 & Seq 4, Fix 404 Tax Condition, & End-to-End Pipeline Resilience
- **Analisis Mendalam Penyebab Error 404 pada Seq 4**:
  - Pada Line 1 PO `450015355`, item tidak dikenakan PPN di Maximo (`taxcode1` = NULL, `taxRate = 0`). Di SAP untuk Line 1, pricing element yang ada hanyalah `PMP0` (step 60) dan `DCD1` (step 910), **tidak ada condition DRG1 (step 200)**.
  - Karena `DRG1` tidak ada, kode sebelumnya jatuh ke fallback hardcoded dummy: `PricingProcedureStep='200'`, `PricingDocumentItem='000001'`, `PricingProcedureCounter='001'`, dan `PurchaseOrderItem='00001'`.
  - Format key di SAP OData v4 tidak memakai leading zeroes (`000001`, `001`, `00001`), melainkan format angka asli SAP (`'1'`, `'1'`, `'1'`).
  - Karena entity key dummy tersebut tidak ada di SAP, request PATCH ke key fiktif menghasilkan HTTP `404 Not Found (Unspecified provider error)`.
- **Perbaikan Dinamis Seq 3 & Seq 4 (`po_change.go`)**:
  - **Seq 3 (Harga)**: Mengambil seluruh key secara dinamis dari respons/query `priceElement` di SAP: `peItemNum` (misal `"1"`), `PricingDocument` (misal `"1000000023"`), `PricingDocumentItem` (misal `"1"`), `PricingProcedureStep` (`"60"`), dan `PricingProcedureCounter` (`"1"`).
  - **Seq 4 (Tax)**:
    - Kasus A (Ada `DRG1` di SAP): Key diambil 100% dari elemen `DRG1` SAP (`taxElement`), lalu di-PATCH dengan `ConditionRateAmount: taxRate`.
    - Kasus B (Tanpa PPN di DB & SAP, `taxRate == 0`): Status pajak sudah sesuai (rate 0). Dicatat sebagai `SUCCESS (200)` tanpa menembak entity fiktif ke SAP, menghindari 404.
    - Kasus C (Revisi PO menambahkan PPN, `taxRate > 0` tapi belum ada DRG1 di SAP): Dilakukan `POST` ke navigation `/PurchaseOrderItem(...)_PurOrdPricingElement` untuk membuat elemen pajak baru.
- **Ketahanan Seq 5 & Seq 6**:
  - Seq 5 (Note) dan Seq 6 (Cost Center) menggunakan key `peItemNum` dari SAP, dan jika PATCH mengembalikan 404 (entitas belum terbuat di SAP), secara otomatis melakukan fallback `POST` ke navigation property terkait (`_PurchaseOrderItemNote` dan `_PurOrdAccountAssignment`).
  - Web Panel preview di `dashboard.html` diperbarui agar menampilkan format key dinamis (`itemNum`, step 60, counter 1).

### P. Preservasi Format Padded Key Seq 3 & Seq 4, Fix Step '200' Tax, & Resilience Seq 1 - Seq 6
- **Konfirmasi Format Key & Step OData**:
  - Format padding angka dipertahankan penuh sesuai Excel mapping dan arahan user:
    - `PurchaseOrderItem='00001'` (5 digit: `%05d`)
    - `PricingDocumentItem='000001'` (6 digit: `%06d`)
    - `PricingProcedureCounter='001'` (3 digit: `001`)
  - **Seq 3 (Change PO Harga)**: Menggunakan `PricingProcedureStep='60'` (atau respon dinamis dari SAP).
  - **Seq 4 (Change PO Tax)**: Menggunakan `PricingProcedureStep='200'` (tidak menggunakan step 60).
  - **Seq 5 (Change PO Note)**: Menggunakan `PurchaseOrderItemNote` dengan key 5-digit (`%05d`), fallback POST `_PurchaseOrderItemNote`.
  - **Seq 6 (Change PO Cost Center)**: Menggunakan `PurOrdAccountAssignment` dengan key 5-digit (`%05d`), fallback POST `_PurOrdAccountAssignment`.
- **Penanganan Ketahanan Seq 4 (Tanpa 404)**:
  - Jika item bebas pajak (`taxRate == 0`) dan belum ada condition DRG1 di SAP: Dicatat sebagai `SUCCESS (200)` verified clean, mencegah tembakan 404 ke entitas yang tidak ada.
  - Jika item kena pajak (`taxRate > 0`): Dilakukan PATCH ke Step `200`. Jika entitas DRG1 belum pernah terbuat di SAP (return 404), otomatis fallback POST ke navigation property `_PurOrdPricingElement` untuk meng-create DRG1 di SAP.
- **Support Alias Field TaxCode di Maximo Staging**:
  - Menambahkan alias `taxcode`, `tax_code`, `taxco`, `taxcode1` pada unmarshaler `MaximoPOLine` di `model.go` agar tarif PPN selalu terbaca presisi dari staging SQL Server.

### Q. Export JSON Maximo Invoice & General Journal dari Data Nyata PostgreSQL
- **Pengecekan Data Nyata PostgreSQL**:
  - Tabel `sap_gl_line_items` di database PostgreSQL `bpi_middleware_db`:
    - Dokumen `RE` (Invoice with PO): contoh `5100000007` (2 lines)
    - Dokumen `KR` (Invoice Non-PO): contoh `1900000018` (2 lines)
    - Dokumen `SA` (General Journal / GJ): contoh `100000001` (6 lines)
  - Melakukan transformasi menggunakan `BuildMxInvoiceFromGL` sesuai spesifikasi file Excel `BPI_MAPPING_API_MAXIMO_to_SAP(FinanceModule).xlsx`.
  - Penambahan pembersihan trailing quote pada field `Vendor` (`strings.Trim(..., "\"")`) di `finance_maximo.go`.

### R. Fitur Kirim ke Maximo di Tab G/L Line Item (3/4), Seleksi Dokumen, & Penanganan Flagging/Timestamp
- **Penambahan UI & Kontrol di Tab GL Line Item (3/4)** (`finance.html`):
  - Menambahkan checkbox seleksi pada setiap baris tabel dokumen akuntansi dan checkbox *Select All* pada header tabel (`#checkAllGL`).
  - Menambahkan tombol utama **Kirim ke Maximo (<span id="countSelectedGL">0</span>)** di toolbar atas tabel yang secara dinamis menghitung jumlah dokumen yang dicentang.
  - Menambahkan tombol aksi per baris **Kirim** (berwarna outline hijau dengan icon send) di sebelah tombol *Detail SAP* untuk mempermudah testing kirim satu per satu.
  - Menampilkan visual indikator status pengiriman pada kolom **FLAGGING SEND TO MAXIMO**:
    - `Terkirim (Y)`: badge hijau jika dokumen sudah berhasil diekspor ke Maximo (`mex.status = 'EXPORTED'`).
    - `Belum Kirim (X)`: badge abu-abu jika belum dikirim.
  - Menampilkan timestamp riwayat ekspor pada kolom **TIME STAMP SEND TO MAXIMO** (format `YYYY-MM-DD HH:MM:SS`).
- **Penyempurnaan Backend Export & SQL Server Maximo (`sqlserver_mxinvoice.go`, `maximo_export_repo.go`, `finance_maximo.go`)**:
  - Dukungan pengiriman selektif via `DocKeys` dan `DocNumbers`: `ListGLDocumentsForExport` memfilter dokumen berdasarkan parameter yang dipilih oleh user.
  - **Fix SQL Server Overflow**: Mengatasi error `The conversion of the nvarchar value '5100000007' overflowed an int column` pada kolom `dbo.mxinvoice.costlinenum` (tipe `INT` 32-bit di Maximo). Nilai `costlinenum` di-parse aman dengan `costLineNumArg(s, fallback)` sehingga jika nomor dokumen melebihi batas 32-bit INT (2.147.483.647), otomatis fallback ke `InvoiceLineNum` (misal 1, 2, dst) sesuai standar skema Maximo `INVOICECOST`.
  - **Live Verification**: Telah diverifikasi langsung terhadap SQL Server database Maximo (`MAX_BPI_TEST`): dokumen `5100000007` dan `1900000018` berhasil ditulis ke `dbo.mxinvoice` dan `dbo.mxin_inter_trans`, tercatat di `maximo_invoice_exports`, dan tabel GL di Panel otomatis menampilkan status `Terkirim (Y)` dengan timestamp nyata.

### S. Direct Insert ke dbo.mxinvoice, Filter Payment Proposal (GetDataPaymentPeriod), & Format Bank File (BRI & MUFG)
- **Direct Insert ke `dbo.mxinvoice` (Tanpa `dbo.mxin_inter_trans`)**:
  - Di `sqlserver_mxinvoice.go`, seluruh operasi penulisan ke tabel perantara `dbo.mxin_inter_trans` ditiadakan.
  - Nilai `transid` diambil langsung dari `dbo.mxinvoice` menggunakan locking:
    `SELECT ISNULL(MAX(transid), 0) FROM dbo.mxinvoice WITH (UPDLOCK, HOLDLOCK)`.
  - Tiap baris dokumen menginkremen `baseTransID++` dan langsung ditulis secara atomik ke tabel utama `dbo.mxinvoice`.
- **Aturan Filter Penarikan Payment Proposal (RICEF 5 - `GetDataPaymentPeriod.xlsx`)**:
  - Pada CDS view / API F110 SAP, saat proposal pertama kali dibuat, `PaymentRunIsProposal = true`. Saat payment run dieksekusi, SAP menghasilkan baris kedua dengan `PaymentRunIsProposal = false` untuk dokumen yang sama.
  - Implementasi fungsi `filterAndMapPaymentProposals(recs)` di `finance_pull.go`:
    - Mengelompokkan dokumen berdasarkan `AccountingDocument + "/" + FiscalYear`.
    - **Dikecualikan / Tidak Ditarik**:
      - Dokumen dengan `AccountingDocument` kosong atau `FiscalYear` bernilai `"0000"` / kosong.
      - Dokumen yang memiliki catatan `PaymentRunIsProposal = false` (tanda sudah pernah dieksekusi).
      - Dokumen yang muncul di lebih dari 1 `PaymentRunID`.
      - Baris dengan `PaymentRunIsProposal != true`.
    - **Hanya Ditarik**: Dokumen dengan status murni proposal (`PaymentRunIsProposal = true`), muncul di tepat 1 `PaymentRunID`, dan tahun fiskal valid (misal `1900000019` pada Run `0004`).
    - Ditambahkan fungsi `TruncatePaymentProposals(ctx)` di `finance_repo.go` agar setiap sinkronisasi proposals di-refresh bersih tanpa meninggalkan data lama yang sudah tereksekusi.
- **Standarisasi Generator File Bank BRI & MUFG/BTMU**:
  - **MUFG / BTMU (`BuildBTMUFile`)**:
    - Menghasilkan tepat 30 kolom terbungkus tanda kutip ganda `"` dengan pemisah koma `,` sesuai file `AX-BTMU-Generate_Text_File-1_10_2026 (B).csv`.
    - Kode cabang otomatis: `3665` untuk IDR, `3655` untuk USD.
    - Jenis transfer otomatis: `Book Transfer` (jika rekening/bank vendor MUFG/BTMU/BOTK), `Foreign Remittance` (USD), atau `Domestic` (IDR).
    - Menolak mata uang non-domestik selain IDR/USD (misal SGD).
  - **BRI (`BuildBRIFile`)**:
    - Menghasilkan tepat 36 kolom (21 kolom data + 15 kolom trailing kosong `|||||||||||||||`) dengan pemisah pipa `|` sesuai file `AX-BRI-Generate_Text_File-1_10_2026 (B).csv`.
    - Kolom 2: Prefix `"BRI"` + `PaymentDocument` (misal `BRI5637331931`).
    - Kolom 3: `"IFT"` untuk sesama BRI (`BRINIDJA`, `002`, `BBRI`) atau `"LLG"` untuk bank lain.
    - Kolom 4: Format timestamp `YYYYMMDDHHMM`.
    - Kolom 13: Deskripsi vendor nama + `- Reference` jika field referensi ada.
    - Kolom 19: Nomor telepon diawali `0` (`081234567890`).
  - Unit test `TestBuildBTMUFile_MatchesSample`, `TestBuildBRIFile_MatchesSample`, dan `TestFilterAndMapPaymentProposals` **100% PASS**.

### T. Fix Tombol Bank File, Flagging Status Generate BTMU/BRI, Seleksi Proposal, & Preservasi Data Sync
- **Root Cause & Fix Tombol File BTMU / File BRI Tidak Berfungsi**:
  - *Penyebab*: Fungsi `finBankFile(bank)` didefinisikan secara lokal di dalam closure IIFE `(function() { ... })()`, sehingga pemanggilan inline `onclick="finBankFile('BTMU')"` gagal menemukan fungsi di scope `window` (`ReferenceError: finBankFile is not defined`). Selain itu, elemen anchor `<a>` yang dibuat untuk download blob tidak dimasukkan ke dalam DOM (`document.body.appendChild(a)`) dan `URL.revokeObjectURL(a.href)` dipanggil sinkron seketika sehingga browser membatalkan proses download.
  - *Perbaikan*:
    - Mengintegrasikan fungsi ke objek global: `window.finBankFile = async function(bank) { ... }`.
    - Menempelkan elemen `<a>` ke `document.body` sebelum `.click()` dan menunda `revokeObjectURL` 1 detik via timer.
    - Menambahkan header `Access-Control-Expose-Headers: Content-Disposition` pada backend Engine dan Panel Proxy agar browser dapat membaca nama file unduhan secara akurat.
- **Flagging Status Generate BTMU / BRI di Database & UI**:
  - Menambahkan kolom `is_generated_btmu`, `generated_btmu_at`, `is_generated_bri`, dan `generated_bri_at` pada tabel `sap_payment_proposals` serta model `model.PaymentProposal`.
  - Pada tabel UI `tblPayment`, ditambahkan kolom **Status Bank** dengan badge visual:
    - `BTMU` (hijau) bila sudah pernah di-generate sebagai BTMU.
    - `BRI` (biru) bila sudah pernah di-generate sebagai BRI.
    - `Belum` (abu-abu border) jika belum pernah di-generate.
  - Saat file bank berhasil diunduh, backend otomatis menandai baris yang di-generate via `MarkPaymentProposalsGenerated` dan me-refresh tabel secara instan.
- **Fitur Seleksi / Checkbox Dokumen Proposal**:
  - Menambahkan checkbox individual `.pay-check` pada setiap baris proposal dan checkbox `#checkAllPayment` pada header tabel.
  - Menambahkan counter dinamis pada tombol `#btnFileBTMU` dan `#btnFileBRI` serta keterangan pemilihan dokumen.
  - Jika satu atau beberapa baris dicentang, generator bank hanya memproses dokumen yang dipilih (`?keys=...`). Jika tidak ada yang dicentang, sistem otomatis memproses seluruh baris sesuai filter/pencarian.
- **Preservasi Data Sinkronisasi (Append/Upsert Tanpa Truncate)**:
  - Perintah `TruncatePaymentProposals` pada `SyncPaymentProposals` ditiadakan.
  - Penarikan data baru dari SAP tidak lagi menghapus data proposal sebelumnya, melainkan menyisipkan data baru dan memperbarui data yang ada tanpa menimpa status generate yang sudah tersimpan.

### U. Multi-Layer Anti-Duplication Protection for Maximo Export (dbo.mxinvoice)
- **Problem Statement**:
  - Dokumen akuntansi SAP yang sudah pernah dikirim ke Maximo (seperti `1900000018`, `1900000019`, `100000001`, `100000003`) sebelumnya dapat dikirim ulang berulang kali, menyebabkan baris duplikat di tabel `dbo.mxinvoice` SQL Server Maximo.
- **Implementasi Proteksi**:
  - Database SQL Server Maximo diperiksa secara atomik via `COUNT(1)` dengan lock `UPDLOCK, HOLDLOCK`.
  - Backend menolak pengiriman duplikat jika bukan mode replace.
  - Query CTE pembersihan duplikat disediakan untuk membersihkan data sisa pengujian sebelumnya.

### V. Kirim Ulang (Replace) Maximo via Golang, Multi-Row Journal Items, & BTMU CSV Format Fix
- **Fitur Kirim Ulang & Replace Data Maximo Murni dari Sisi Golang (Tanpa Ubah DB Maximo)**:
  - Database Maximo SQL Server tidak diubah struktur tabel, constraint, maupun trigger-nya.
  - Pada baris dokumen berstatus `Terkirim (Y)`, tombol aksi menampilkan tombol **"Kirim Ulang"** (`btn-gl-resend-single`) dan checkbox tetap aktif sehingga dapat dipilih.
  - Saat tombol "Kirim Ulang" atau bulk export dokumen yang sudah terkirim diklik, sistem memunculkan alert konfirmasi bahwa kirim ulang akan me-**replace** data yang sudah ada di Maximo dan menambahkan data/detail terbarunya.
  - Jika dikonfirmasi (`replace: true`), di dalam transaksi Golang di `sqlserver_mxinvoice.go`:
    1. Melakukan `DELETE FROM dbo.mxinvoice WHERE invoicenum = @p1` untuk menghapus data lama dokumen tersebut.
    2. Meng-insert baris-baris terbaru secara atomik dengan `transid` baru.
  - Bila `replace: false` (kirim normal) dan dokumen sudah ada di Maximo, transaksi ditolak untuk mencegah terjadinya duplikasi.
- **Aturan Mapping Jurnal (SA - Sesuai Aturan Excel "IF Cost center not blank then post data to maximo")**:
  - Di `finance_maximo.go`, logika `BuildMxInvoiceFromGL` untuk `JOURNAL` diperbarui agar menyaring baris jurnal: hanya baris yang memiliki **Cost Center tidak kosong (`CostCenter != ""`)** yang di-post ke `dbo.mxinvoice`.
  - Baris balance/clearing ledger atau baris tanpa Cost Center dilewati.
  - Hasil: Dokumen `100000001` menghasilkan tepat **1 baris detail** (karena hanya baris 1 yang punya Cost Center `51101101`), sedangkan Dokumen `100000003` menghasilkan **2 baris detail** (karena baris 1 dan baris 2 keduanya memiliki Cost Center `10201`).
- **Aturan Mapping Invoice (RE, KR - Tab GL Line Item 3/4)**:
  - Baris AP (Hutang Dagang / Supplier) mendefinisikan `InvoiceLineNum`, `Vendor`, `GLDebitAcct` (Akun Hutang), `LineCost` (Total nilai invoice AP dalam USD), `InvoiceDesc`, dan `BPIGRNNUMBER` (Assignment).
  - Baris non-AP (Item / Beban) mendefinisikan `ItemNum` (Line item dari baris non-AP), `PONum` (Purchasing Document), `POLineNum`, `Quantity`, dan `BudgetCode` (Cost Center).
  - Terverifikasi pada dokumen `5100000005` (Gambar 4): `ItemNum = 2`, `LineNum = 1`, `Vendor = VND-0001`, `GLDebit = 211003`, `Cost = 7304.63 USD`, `Site = 2000`, `Budget = 10001`, `BudgetNum = 100012026`.
- **Standarisasi Format File Bank BTMU/MUFG (Sesuai File `BPI - Mapping file bank MUFG.csv`)**:
  - Pemisah menggunakan titik koma `;`, diawali dengan `;` (leading semicolon), tanpa tanda kutip ganda `"` sama sekali:
    `;3665IDRCUA5100015546;261001;PT. CAHAYA DEWA;Domestic;IDR;40090980.00;;;;;PT. BANK CENTRAL ASIA, TBK.;;2886866868;PT. CAHAYA DEWATA NUSANTARA/JAKARTA;;3;RRCR0142+;OUR`
  - Kode kliring default `3`, kode instruksi `RRCR0142+`, charge bearer `OUR`.
  - Otomatis terbagi rapi ke kolom Excel (Kolom A kosong, data mulai dari Kolom B) di Windows / regional Indonesia.
  - Unit test `TestBuildBTMUFile_MatchesSample` $\rightarrow$ **100% PASS**.

### W. RICEF 5, 6, 7, dan 8/9 Enhancement (Kurs KMK OData RAP Batch, Reimbursement History Sync, Payment Proposal Multi-Doc, & Parking Aset Deep Payload)
- **RICEF 6: Kurs KMK OData RAP v4 Batch (`$batch` dengan `dependsOn`)**:
  - Format request disesuaikan dengan RAP Business Object `z_fi_sd_currencyexchangerate/0001/$batch` tanpa `atomicityGroup`.
  - Menggunakan atribut OData v4: `ExchangeRateEffectiveDate`, `ExchangeRateTypeForEdit: "M"`, `SourceCurrencyForEdit`, `TargetCurrencyForEdit`, `ExchangeRateEffectiveDateFoEd`, `ExchangeRateQuotation: "D"`, `AbsoluteExchangeRate`.
  - Nilai kurs diambil dari `rate_per_unit` dengan pembulatan ke atas (*ceiling* / `math.Ceil(rate)`).
  - Chain dependency berurutan menggunakan `"dependsOn": ["<prev_id>"]` (Request 2 bergantung pada 1, 3 bergantung pada 2, dst.).
  - Auto-reverse: Khusus pasangan mata uang `USD` $\rightarrow$ `IDR`, otomatis dibuatkan 1 baris balikan `IDR` $\rightarrow$ `USD` dengan rate yang sama.
- **RICEF 7: Reimbursement & History Batch Sync (Gambar 1)**:
  - Query daftar supplier invoice dihubungkan langsung ke tabel `reimbursement_requests` (dengan fallback ke `documents`), sehingga invoice tetap terlihat meskipun antrean dibersihkan.
  - Nama file pada tabel "Riwayat upload" dapat diklik untuk memfilter invoice sesuai `batch_id` pada tabel atas, disertai tombol "Tampilkan Semua".
  - Ditambahkan tombol aksi **"Hapus" (Delete)** per riwayat batch (`DELETE /api/finance/supplier-invoices/batches/:id`) yang menghapus record batch, detail baris reimbursement, dan antrean pengiriman secara bersih.
- **RICEF 5: Payment Proposal Multi-Doc & Filter Run ID**:
  - Ditambahkan kolom `AccountingDocument` (`accounting_document`) pada model Go, skema database, tabel Web Panel, dan filter OData SAP (`to_PaymentProposalItem/AccountingDocument`).
  - Ditambahkan input filter `Payment Run ID` pada toolbar "Tarik dari SAP" (`/sync/payment?run_id=...`) untuk memfilter request OData `$filter=PaymentRunID eq '<run_id>'`.
  - Pencarian tabel Payment Proposal diperluas untuk mencakup `AccountingDocument`, `PaymentRunID`, `Supplier`, `PaymentDocument`, dan `CompanyCode`.
- **RICEF 8 & 9: Parking Aset Deep Payload OData V4 (Sesuai `Ricef 8 Mapping Post SAP.xlsx` & Gambar 4)**:
  - Menghilangkan Error 400 OData dengan membangun deep structure lengkap:
    - Hardcoded parameters: `ReferenceDocumentItem = "1"`, `BusinessTransactionType = "RA10"`, `DebitCreditCode = "S"`, `FixedAssetYearOfAcqnCode = "2"`, `BaseUnitSAPCode = "ST"`, `BaseUnitISOCode = "PCE"`, `AccountingDocumentType = "AA"`.
    - Deep nested array `_Ledger`: Ledger `0L` (Valuation Area `01` dan `15`) dan Ledger `2L` (Valuation Area `32`).
    - Penambahan field `document_header_text` (`AccountingDocumentHeaderText`).
    - Validasi panjang input: `reference` max 18 karakter (`AssignmentReference`), `item_text` max 50 karakter (`DocumentItemText`), dan `document_header_text` max 100 karakter.
    - Master Data Offsetting Account (`master_offsetting_accounts`) dengan data awal `121112` (`Construction in Progress - CIP`) dan lookup dropdown datalist pada Web Panel.

### X. Penyempurnaan Sequence 6 PO Change, Accounting Doc Payment Proposal, GRN Service Receipt, UI Aset POSTED Read-Only & Master Offsetting, dan Reimbursement Sync Tracking
1. **Change PO Sequence 6 (Cost Center Update Path - Gambar 1)**:
   - Path OData v4 disesuaikan dengan format entity set SAP S/4HANA yang tepat:
     `%s/PurchaseOrderAccountAssignment(PurchaseOrder='%s',PurchaseOrderItem='%s',AccountAssignmentNumber='%s')`.
   - Menggunakan format unpadded item (`'1'`) dan fallback `AccountAssignmentNumber = '1'`.
   - Menghapus format path navigasi lama yang menyebabkan error.
   - Unit test `TestExecutePOChangePipeline` diperbarui $\rightarrow$ **100% PASS**.

2. **RICEF 5: Accounting Document Payment Proposal & Perapihan Tabel (Gambar 2)**:
   - Mengambil `AccountingDocument` dari detail SAP CDS view (`AccountingDocument`, `BELNR`, atau `DocumentReferenceID`) seperti dokumen `1900000014` dan `5100000006`.
   - Perbaikan filtering OData CDS: jika field `FiscalYear` tidak dikembalikan SAP CDS view, otomatis di-derive dari `PaymentRunDate` atau tahun berjalan sehingga proposal tidak terfilter keluar.
   - Tampilan tabel Payment Proposal dirapikan: nama rekanan diambil dari `OrganizationBPName1`, format font monospace rapi untuk nomor rekening dan dokumen bayar, penambahan badge status Accounting Doc, serta alignment kolom yang proporsional.

3. **Purchasing: Dukungan GRN Jasa dari Tabel Maximo `[dbo].[axservicereceipt]` (Gambar 5, 6, 7)**:
   - Dukungan dinamis pada sinkronisasi GRN untuk membaca tabel Maximo penerimaan jasa `axservicereceipt`.
   - Mapping skema tabel:
     - `grnnumber` $\rightarrow$ `BPIGRNNUMBER` dan `PACKINGSLIPNUM`
     - `quantity` $\rightarrow$ `QTY`
     - Konversi nomor PO Maximo ke SAP (prefix 45 dan 47)
     - Movement Type: `RECEIPT` = 101, `RETURN` = 122, `CANCEL`/`VOIDRECEIPT` = 102
   - Menambahkan unit test `TestSyncService_TransformGRN_ServiceReceipt_Image7` $\rightarrow$ **100% PASS**.

4. **RICEF 8/9: Responsive Parking Aset, Mode Lihat POSTED (Read-Only), & Master Data Offsetting Account (Gambar 3)**:
   - Form Parking Aset dibuat responsive menggunakan grid modern Bootstrap (`row g-3`).
   - Dokumen berstatus `POSTED` dilengkapi tombol baru **"Lihat"** (`data-view`):
     - Form diisi dengan data dokumen tersebut.
     - Seluruh input form dinonaktifkan (`disabled = true`) dan diberi warna latar abu-abu (`#e9ecef`) agar tidak bisa diedit.
     - Muncul banner peringatan bahwa dokumen dalam mode hanya baca (Read-Only).
     - Tombol "Simpan" disembunyikan dan digantikan dengan tombol "Tutup Pratinjau".
   - **Menu / Kartu Master Data Offsetting Account**:
     - Ditambahkan kartu pengelolaan Master Data Offsetting Account di Tab Aset dengan form tambah akun (Nomor Akun & Deskripsi) serta tabel daftar akun lengkap dengan tombol hapus.
     - Backend API CRUD: `GET /assets/offsetting-accounts`, `POST /assets/offsetting-accounts`, dan `DELETE /assets/offsetting-accounts/:account_no`.

5. **RICEF 7: Reimbursement Sumber File, Tombol "Lihat Data", & Sinkronisasi Tracking (Gambar 4)**:
   - Ditambahkan kolom **File Sumber** pada tabel "Daftar Pengajuan Supplier Invoice" agar jelas dari file Excel mana transaksi tersebut berasal.
   - Pada tabel "Riwayat upload", ditambahkan tombol **"Lihat Data"** yang memfilter tabel atas sesuai batch ID tersebut dan auto-scroll ke tabel invoice.
   - Sinkronisasi antrean tracking dokumen (`documents`):
     - Kolom **Status Antrean** menampilkan badge apakah data sudah berada di antrean tracking (`QUEUED`, `SENT`, `FAILED`) atau `Belum di Antrean`.
     - Tombol aksi **"Post ke Antrean"** (`POST /api/finance/supplier-invoices/:id/enqueue`) untuk memasukkan kembali invoice individual yang belum di antrean.
     - Tombol aksi **"Hapus"** (`DELETE /api/finance/supplier-invoices/:id`) untuk menghapus transaksi individual secara bersih.

6. **Fix: PostgreSQL JSONB Coalesce Error & Global Scope JS `loadInvoice` (Gambar Upload User)**:
   - **PostgreSQL JSONB Casting**: Pada query `ListReimbursementRequestsByBatch` dan `GetReimbursementRequestByID` di `finance_repo.go`, fungsi `COALESCE(r.raw_data, '')` menyebabkan error PostgreSQL `SQLSTATE 22P02: invalid input syntax for type json` karena Postgres mencoba meng-cast string kosong `''` ke tipe JSONB. Diperbaiki menjadi `COALESCE(r.raw_data::text, '')`.
   - **Expose Window Scope**: Fungsi `loadInvoice` di `finance.html` kini diekspos ke objek `window.loadInvoice` sehingga tombol `onclick="window.loadInvoice('')"` ("Tampilkan Semua Data") tidak lagi menghasilkan `Uncaught ReferenceError: loadInvoice is not defined`.
   - **Banner Nama File Interaktif**: Banner filter batch kini menampilkan nama file yang sedang difilter (misal: *Form Template Bussiness Trip BT1008.xlsx (Batch #4)*).
   - Pengujian live DB query membuktikan data batch 4 (2 record) dan seluruh batch (8 record) tampil normal tanpa error.

7. **Tombol "Retry" Dokumen Error & Tampilan Pesan Error SAP (Gambar Permintaan User)**:
   - **Tombol Retry di Kolom Aksi**: Dokumen dengan status antrean `error_data`, `error_conn`, `failed`, atau `blocked` kini memiliki tombol kuning **"Retry"** dengan icon putar (`bi bi-arrow-repeat`).
   - **Feedback Interaktif**: Saat diklik, tombol berubah menjadi spinner *"Mengirim..."*, mengirim request ke `POST /api/finance/supplier-invoices/:id/retry`, dan memunculkan toast alert hasil pengiriman.
   - **Eksekusi Langsung ke SAP**: Endpoint backend `RetrySupplierInvoice` mereset status dokumen ke `'pending'`, memicu `PushDocumentsToSAP(ctx)` secara langsung, dan menyinkronkan status hasil posting (`SUCCESS` atau `FAILED`) ke tabel `reimbursement_requests` dan `documents`.
   - **Pembersihan Pesan Error SAP**: Menambahkan helper `cleanSAPErrorMessage` yang mem-parsing JSON error OData SAP (seperti `Cost center A000/19031 does not exist...` atau `Vendor 182258 is not defined in company code 1000`) agar tampil bersih dan mudah dibaca di kolom *Pesan / Info* tabel monitoring.

8. **One-Time Seed (`seed_history`), Update Mapping V1.0 (Tab 7), Edit Master Data Offsetting & Kebijakan, serta Rule Amount Tanpa SUM per Employee**:
   - **Fix Data Terhapus Muncul Lagi Saat Restart**:
     - Tabel `seed_history` ditambahkan di `enhancement.sql`; `seedReimbursementMappings` (`reimbursement_gl_mappings_v1_0_new`) dan `seedOffsettingAccounts` (`offsetting_accounts_v1`) kini hanya berjalan **sekali**. Data yang dihapus/diubah user di DB tidak lagi di-insert ulang saat aplikasi restart.
   - **CRUD Edit Penuh di DB & Panel**:
     - Ditambahkan endpoint `PUT /reimbursement-mappings/:id` (`UpdateReimbursementMapping`) dan `PUT /assets/offsetting-accounts/:account_no` (`UpdateMasterOffsettingAccount`), beserta tombol **Edit** dan **Batal** di UI `finance.html` untuk kedua tabel (`tblReimbMap` dan `tblOffsetting`).
   - **Update Mapping Kebijakan -> GL & Budget Code V1.0 (`MainAccount Mapping Rmb & BT new V1.0.xlsx`)**:
     - Memperbarui `DefaultReimbursementMappings` dan data DB: Medical/Maternity/Glasses `CIP = 515018`, `NON_CIP = 615018` (`10081`); Club Membership/Bantuan `CIP/NON_CIP = 615019` (`10131`); Domestic/International `CIP = 515027`, `NON_CIP = 615027` (`19031`).
   - **Reimbursement & Business Trip Amount (Gambar 2 & 3)**:
     - Menghapus kondisi `IF Employee nya sama Amount nya di SUM` untuk `InvoiceGrossAmount` dan `SupplierInvoiceItemAmount`: setiap transaksi memakai `Total Reimbursement Paid Amount` (Reimbursement) / `Approved Expense Amount` (Business Trip) masing-masing tanpa di-SUM lintas Employee/Requested By.

9. **Update Pipeline Change PO (`po_change.go` & `po_change_test.go`) Sesuai Sheet `Change PO` Baru**:
   - **Deteksi Perubahan Line Item via Live SAP**: Menambahkan `fetchExistingSAPPOItems` & `classifyPOChangeItems` yang mengambil item PO aktif dari SAP (`GET /PurchaseOrder('{PO}')/_PurchaseOrderItem`, dengan fallback ke dokumen `PO` di PostgreSQL) untuk memisahkan item baru (**Nambah Line Item `POST /PurchaseOrder/{PO}/_PurchaseOrderItem`**), item yang dihapus (**Close Line Item `PATCH` `IsCompletelyDelivered: true`**), dan item existing untuk di-update.
   - **Pipeline Sequence 1 s/d 7**:
     - **Seq 1**: Change PO Header (`PATCH /PurchaseOrder('{PO}')`).
     - **Seq 2a (New Step)**: `Delete DRG1` (`DELETE /PurOrderItemPricingElement(...,PricingProcedureStep='200',...)`) sebelum item update (jika `DRG1` ada di SAP; skip jika belum ada) untuk mencegah error SAP `06/218`.
     - **Seq 2b**: `Change PO Item` (`PATCH /PurchaseOrderItem(...)`) kini menyertakan `"NetPriceAmount"` pada payload.
     - **Seq 3**: `Change PO Harga` (`PATCH /PurOrderItemPricingElement(...,PricingProcedureStep='060'/'080',...)`) dengan URL GET pricing element yang memprioritaskan format sheet `/PurchaseOrderItem/{PO}/{Item}/_PurOrdPricingElement`.
     - **Seq 4 (New Step)**: `Post DRG1` (`POST /PurchaseOrderItem/{PO}/{Item}/_PurOrdPricingElement`) untuk semua item (tarif `0` jika pajak kosong, konsisten dengan PO create awal).
     - **Seq 5 & 6**: `Change PO Item Note` (`PATCH`) -> jika error (tidak hanya 404), lanjut ke Seq 6 `Create PO Item Note` (`POST /PurchaseOrderItem/{PO}/{Item}/_PurchaseOrderItemNote`).
     - **Seq 7**: `Change PO Cost Center` (`PATCH /PurchaseOrderAccountAssignment(...)`).
   - **Verifikasi**: `go test -v ./internal/service -run TestExecutePOChangePipeline` (5 test PASS) dan `go build ./...` (PASS).

10. **Perbaikan Payload SAP `A_SupplierInvoice` (Business Trip & Reimbursement)**:
   - **Penambahan `to_SuplrInvcItemPurOrdRef` (`finance.go`, `finance_excel.go`)**: Menambahkan `SAPSupplierInvoicePurOrdRefItem` ke `SAPSupplierInvoicePayload` dengan hardcode `SupplierInvoiceItem="1"`, `PurchaseOrder="0"`, `PurchaseOrderItem="10"`, `DocumentCurrency="IDR"`, `SupplierInvoiceItemAmount="0"`, `QuantityInPurchaseOrderUnit="0"`, `PurchaseOrderQuantityUnit=""`, `TaxCode="V0"`, dan `SupplierInvoiceItemText` (BT: `Request Type + Destination`; Reimb: `Reimbursement Notes`).
   - **Penyelarasan Header & Item Mapping**:
     - `TaxDeterminationDate` kini memakai `PostingDate` (sebelumnya `DocumentDate`).
     - `SupplierInvoiceIDByInvcgParty` kini memakai `InvoicingParty` (kode vendor/Employee ID) sesuai sheet mapping.
     - Prioritas `Reimbursement Notes` di atas `Benefit Name 1` untuk `SupplierInvoiceItemText` serta `AssignmentReference` blank jika `Benefit Name 1` kosong (`finance_talenta.go`).
     - `RetrySupplierInvoice` dan `EnqueueSupplierInvoice` kini memakai helper `buildSupplierInvoiceDocument` agar dokumen antrean/retry juga memperbarui `sap_payload`.
   - **Verifikasi**: `go test -v ./internal/service -run "TestNormalizeTalenta|TestParseAndBuildSupplierInvoices|TestSupplierInvoicePayload_MatchesBPITemplate|TestBuildSupplierInvoices"` (8 test PASS) dan `go build ./...` (PASS).

11. **Penambahan Header `AssignmentReference` & `SupplierPostingLineItemText` pada Payload SAP `A_SupplierInvoice`**:
   - **Header Baru (`finance.go`, `finance_excel.go`)**:
     - Menambahkan `"AssignmentReference"` di header dari `EmployeeName` (`Full Name` pada Reimbursement, nama dari `Requested By` pada Business Trip) dengan batas sementara 50 karakter untuk uji posting SAP.
     - Menambahkan `"SupplierPostingLineItemText"` di header dari `ItemText` (`Reimbursement Notes` pada Reimbursement, `Request Type + Destination` pada Business Trip, maks. 50 karakter).
     - Mengosongkan `to_SuplrInvcItemPurOrdRef[0].SupplierInvoiceItemText` menjadi `""`, sementara `to_SupplierInvoiceItemGLAcct[0].SupplierInvoiceItemText` tetap terisi.
     - Menambahkan fallback kolom `fullname` saat parsing CSV (`ParseSupplierInvoiceFile`).
   - **Verifikasi**: `go test -v ./internal/service -run "TestNormalizeTalenta|TestParseAndBuildSupplierInvoices|TestSupplierInvoicePayload_MatchesBPITemplate|TestBuildSupplierInvoices"` (8 test PASS) dan `go build ./...` (PASS).

12. **Penambahan `InvoiceIsGoodsReceiptBased` pada Step 2 Change PO (`po_change.go`)**:
   - Menambahkan `"InvoiceIsGoodsReceiptBased": true` ke payload `PATCH /PurchaseOrderItem(...)` pada Sequence 2 `executePOItemChangeSequences`.
   - Memperbarui assertion di `TestExecutePOChangePipeline_NormalChange_HitsAllSequences` (`po_change_test.go`).

13. **Pembaruan Mapping Valuation Class GL & Cost Center (DJ-MM-ENH-ZME003)**:
   - Memperbarui 8 baris mapping (`S001`, `S002`, `S003`, `S004`, `S006`, `S007`, `S008`, `S011`) sesuai spesifikasi terbaru di [schema.sql](middleware/database/schema.sql), [finance.sql](middleware/internal/repository/migrations/finance.sql), [finance_mapping_repo.go](middleware/internal/repository/finance_mapping_repo.go), dan [material_config_mapping_repo.go](middleware-panel/repository/material_config_mapping_repo.go).
   - Memastikan baris seed lama (`114001`–`114016`) otomatis termigrasi tanpa menimpa edit manual, serta memindahkan `UPDATE` di `schema.sql` ke setelah `INSERT` seed awal.
   - Memperbarui dan menjalankan test `TestDetermineJournalEntry*` (`6/6 PASS`) serta `go build ./...` pada `middleware` & `middleware-panel` (`EXIT 0`).

14. **Tampilan Koneksi Database & ENV Aktif di Menu System (`/config`)**:
   - Menambahkan endpoint `GET /api/v1/system/connections` (`GetSystemConnections` & helper `parseConnStringInfo`) pada [web_controller.go](middleware/internal/controller/web_controller.go) dan [router.go](middleware/internal/routes/router.go) untuk mengembalikan info koneksi PostgreSQL (`PG_CONN_STRING`), Maximo SQL Server (`SQL_CONN_STRING`), dan ENV SAP Engine (password disensor, support karakter `@` pada password DSN) beserta status ping live.
   - Memperbarui [app_config_controller.go](middleware-panel/controllers/app_config_controller.go) (`collectSystemEnvView`) dan [config.html](middleware-panel/templates/config.html) untuk menampilkan card **Active Database & Environment Connections (.env)** di bagian atas halaman System (`Web Panel PostgreSQL`, `Engine PostgreSQL`, `Maximo SQL Server`, `Middleware Engine API`, dan `SAP ENV`).
   - Menambahkan unit test `TestParseConnStringInfo_HandlesAtInPasswordAndPostgres` dan `TestWebController_GetSystemConnections_ReadsEnvAndMasksPassword` di [web_controller_test.go](middleware/internal/controller/web_controller_test.go).
   - **Verifikasi**: `middleware` (`controller` + `routes` test & `go build ./...` PASS) dan `middleware-panel` (`TestTemplates`, `controllers`, `repository` test & `go build ./...` PASS).

15. **Perbaikan Diagnostik Scheduler & Penambahan File Error/Scheduler Log**:
   - Mengidentifikasi penyebab utama scheduler mati saat deploy Docker: `AUTO_PULL_ENABLED` default `false` di [docker-compose.yml](docker-compose.yml) & [.env.example](.env.example) (yang menjadi Hard Kill di `IsAutoPullActive`), plus `sql.Open` di [main.go](middleware/cmd/server/main.go) tidak mem-ping SQL Server saat startup dan `startPullWorker` diam saat `0 record`.
   - Menambahkan package [logger.go](middleware/internal/logger/logger.go) (rotasi 10 MB) yang menulis `app.log`, `error.log`, dan `scheduler.log` ke `LOG_DIR` (`/app/logs` di Docker), serta logging file di [middleware-panel/main.go](middleware-panel/main.go).
   - Menambahkan `PingContext` SQL Server saat startup + log siklus di `startPullWorker` (`main.go`) & `[ERROR]` pada `PullDataFromSQLServer` (`sync_service.go`), serta endpoint `GET /api/v1/system/logs?type=error|scheduler|app` (`web_controller.go`, `router.go`).
   - Memperbarui [docker-compose.yml](docker-compose.yml), [docker.yml](docker.yml), [.env.example](.env.example), dan `.dockerignore` (`AUTO_PULL_ENABLED=true`, mount `./logs/middleware:/app/logs` & `./logs/panel:/app/logs`).
   - **Verifikasi**: `middleware` (`logger`, `controller`, `routes` test & `go build ./...` PASS) dan `middleware-panel` (`TestTemplates`, `controllers`, `repository` test & `go build ./...` PASS).

16. **Perbaikan Error `Invalid column name 'bpicoa'` di SQL Server & Logging Transform (`sqlserver.go`, `sync_service.go`)**:
   - Menambahkan `getTableColumns`, `buildExtractPOQuery`, dan `buildExtractPRQuery` di [sqlserver.go](middleware/internal/repository/sqlserver.go) menggunakan `INFORMATION_SCHEMA.COLUMNS` agar kolom opsional (`bpicoa` / fallback `gldebitacct`, `bpibudgetcode`, `bpidepartment`, dll) tidak melempar `Invalid column name` pada database `maxIntegration`.
   - Menambahkan log `[WORKER-PULL] Staged ...` dan log `[ERROR]` bila `GetPendingStagingDocuments` atau `UpsertCoreDocument` gagal di [sync_service.go](middleware/internal/service/sync_service.go).
   - Menambahkan unit test `TestBuildExtractPOQuery_HandlesMissingBPICOA` di [sqlserver_test.go](middleware/internal/repository/sqlserver_test.go) (`PASS`) dan `go build ./...` (`EXIT 0`).

17. **Parameter Filter `PULL_IGNORE_TABLES` untuk `mxout_inter_trans.ifacetbname`**:
   - Menambahkan `ParseIgnoredIfaceTables()` & `buildMxoutQueueQuery` di [sqlserver.go](middleware/internal/repository/sqlserver.go) agar baris dengan `ifacetbname` yang masuk daftar `PULL_IGNORE_TABLES` (dipisah koma, case-insensitive) langsung di-skip di SQL (`NOT IN (...)`) dan loop Go.
   - Menampilkan `PULL_IGNORE_TABLES` di log startup `startPullWorker` ([main.go](middleware/cmd/server/main.go)), response `/api/v1/system/connections` ([web_controller.go](middleware/internal/controller/web_controller.go)), serta halaman **System** Panel ([app_config_controller.go](middleware-panel/controllers/app_config_controller.go), [config.html](middleware-panel/templates/config.html)).
   - Menambahkan `PULL_IGNORE_TABLES` di [docker-compose.yml](docker-compose.yml), [docker.yml](docker.yml), [.env.example](.env.example), dan `middleware/.env`.
   - **Verifikasi**: `TestExtractDataOnlyValidDetails` (live SQL Server `1195817` PO `4600000228` PASS), `TestBuildMxoutQueueQuery_AndParseIgnoredIfaceTables` (PASS), `middleware` & `middleware-panel` tests + `go build ./...` (`EXIT 0`).

18. **Perbaikan Error `column "is_sent" of relation "documents" does not exist` pada DB Volume Existing**:
   - Memastikan `MigrateFinance` di [finance_repo.go](middleware/internal/repository/finance_repo.go) menjalankan `EnsureDefaultValues` + `ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_sent / is_processing / sent_at / idempotency_key` terlebih dahulu dan tidak membatalkan `enhancementMigrationSQL` bila `financeMigrationSQL` bermasalah.
   - Menambahkan guard `to_regclass('public.material_config_mappings')` & `to_regclass('public.sap_default_values')` pada blok `ALTER/UPDATE` di [finance.sql](middleware/internal/repository/migrations/finance.sql), serta menaikkan level log gagal migrasi menjadi `[ERROR]` di [main.go](middleware/cmd/server/main.go).
   - **Verifikasi**: `./internal/repository/...` (`PASS`) dan `go build ./...` (`EXIT 0`).

19. **Parameter Whitelist `PULL_ONLY_TABLES` untuk `mxout_inter_trans.ifacetbname`**:
   - Menambahkan `ParseOnlyIfaceTables()`, helper `parseTableListEnv` & `appendInClause`, serta filter `IN (...)` di `buildMxoutQueueQuery` dan guard di `ExtractData` ([sqlserver.go](middleware/internal/repository/sqlserver.go)); `PULL_IGNORE_TABLES` tetap didukung bila diisi.
   - Menampilkan `OnlyTables` / `PullOnlyTables` di log startup `Pull Worker` ([main.go](middleware/cmd/server/main.go)), `/api/v1/system/connections` ([web_controller.go](middleware/internal/controller/web_controller.go)), serta halaman **System** Panel ([app_config_controller.go](middleware-panel/controllers/app_config_controller.go), [config.html](middleware-panel/templates/config.html)).
   - Menambahkan `PULL_ONLY_TABLES` di [docker-compose.yml](docker-compose.yml), [docker.yml](docker.yml), [.env.example](.env.example), dan `middleware/.env`.
   - **Verifikasi**: `middleware` (`repository`, `controller` tests & `go build ./...` PASS) dan `middleware-panel` (`TestTemplates`, `controllers` test & `go build ./...` PASS).

20. **Perbaikan Bulking Kurs KMK (`$batch`), Pagination Exchange Rate, & UX Tab RICEF 6**:
   - Mengubah `QueueExchangeRates` ([finance_service.go](middleware/internal/service/finance_service.go)) agar seluruh mata uang dalam 1 KMK digabung menjadi **1 dokumen batch (`KMK-<nomor>`)** menggunakan `BuildExchangeRateBatchPayload` (bukan 1-per-1 lagi).
   - Menambahkan `executeExchangeRateBatchDocument` & `validateODataBatchResponse` ([finance_hooks.go](middleware/internal/service/finance_hooks.go), [sync_service.go](middleware/internal/service/sync_service.go)) agar `EXCHANGE_RATE` dikirim ke endpoint `.../0001/$batch` dan memvalidasi status setiap item di array `responses`.
   - Menambahkan `ListKMKSummaries`, `RetryExchangeRateDocument`, `DeleteExchangeRateDocument` ([finance_repo.go](middleware/internal/repository/finance_repo.go), [finance_controller.go](middleware/internal/controller/finance_controller.go), [router.go](middleware/internal/routes/router.go)) dan menyertakan `sap_payload` + `sap_response` di `listDocuments`.
   - Menambahkan pagination server-side (`page`, `page_size`, filter `kmk`) di halaman **Exchange Rate** ([exchange_rate_repo.go](middleware-panel/repository/exchange_rate_repo.go), [exchange_rate_service.go](middleware-panel/services/exchange_rate_service.go), [exchange_rate_controller.go](middleware-panel/controllers/exchange_rate_controller.go), [exchange_rates.html](middleware-panel/templates/exchange_rates.html)).
   - Merombak tab **Kurs KMK (6)** ([finance.html](middleware-panel/templates/finance.html)): selector KMK, Preview `$batch` JSON, search/status/page-size + pagination bar, ringkasan error yang rapi (tanpa dump JSON merah panjang), serta tombol Detail, Retry, dan Hapus.
   - **Verifikasi**: `TestBuildExchangeRate*`, `TestBuildKMKBulkDocNo_FitsLimit`, `TestExecuteExchangeRateBatchDocument_PostsToBatchAndValidatesSubResponses`, `./internal/routes/...`, `./internal/controller/...`, `TestTemplates`, `middleware` & `middleware-panel` `go build ./...` → **semua PASS (`EXIT 0`)**.

21. **Perbaikan Error Clamp Tracking Data, Tabel Whitelist Mata Uang KMK + Fix Overflow `DEC(9,5)`, & Asset Parking `document_number` + Export Excel**:
   - **Dashboard Error Clamping ([dashboard.html](middleware-panel/templates/dashboard.html))**: Menambahkan CSS `.error-text-clamped` (clamp 2 baris + ellipsis) serta batas panjang 160 karakter untuk ringkasan pesan agar error `$batch` yang panjang tetap rapi dalam baris (detail penuh tetap di `View Detail`).
   - **RICEF 6 Whitelist Mata Uang & Fix Overflow Body JSON (`CX_SY_CONVERSION_OVERFLOW`)**:
     - Menambahkan tabel `exchange_rate_allowed_currencies` ([schema.sql](middleware/database/schema.sql), [finance.sql](middleware/internal/repository/migrations/finance.sql), `EnsureAllowedExchangeRateCurrencies` di [finance_repo.go](middleware/internal/repository/finance_repo.go)) dengan one-time seed 7 mata uang (`IDR`, `USD`, `JPY`, `SGD`, `GBP`, `AUD`, `EUR` termasuk normalisasi alias `EURO -> EUR`).
     - Menambahkan `ScaleDivisor` (default `1000` untuk `USD/SGD/GBP/AUD/EUR` agar tidak melewati batas 4 digit integer SAP `DEC(9,5) = 9999.99999` seperti `10862` → `10.862`, dan `1` untuk `IDR/JPY`) & `Quotation` (`D`/`I`), plus `BuildExchangeRatePayloadsWithRule` & filtering di `QueueExchangeRates` + `PreviewExchangeRateBatch` ([finance_service.go](middleware/internal/service/finance_service.go)).
     - Menambahkan CRUD API (`/finance/exchange-rates/allowed-currencies`) dan tabel maintenance di tab **Kurs KMK (6)** ([finance.html](middleware-panel/templates/finance.html)), serta memperbaiki double-escape `&amp;` pada header kolom.
   - **RICEF 8 Asset Parking `document_number` (Immutable), `Reference` Editable, & Export Excel**:
     - Menambahkan kolom `document_number` + sequence `asset_acq_doc_seq` (`PA-YYYYMM-NNNNNN`) di tabel staging `asset_acquisitions` ([finance.sql](middleware/internal/repository/migrations/finance.sql), [schema.sql](middleware/database/schema.sql), [finance_repo.go](middleware/internal/repository/finance_repo.go), [model/finance.go](middleware/internal/model/finance.go)).
     - Mengubah `EditAssetAcquisition` ([finance_service.go](middleware/internal/service/finance_service.go)) dan form UI ([finance.html](middleware-panel/templates/finance.html)) agar `document_number` terkunci (`readOnly` & immutable), sedangkan `reference` bisa diedit. `UpdateAssetAcquisitionResult` mendukung pencarian via `document_number` maupun `reference_no`.
     - Menambahkan endpoint `GET /api/v1/finance/assets/acquisitions/export` (`ExportAssetAcquisitionsExcel` dengan pure-Go `.xlsx` writer tanpa dependensi tambahan), tombol **Export Excel (.xlsx)** di header `Parking aset`, kolom `Document Number` di tabel `Parking aset`, dan tampilan `Document Number` + `Reference` terpisah di **Print Form**.
   - **Verifikasi**: `middleware` (`TestBuildExchangeRate*`, `TestBuildExchangeRateBatchPayloadWithRules_ScalesAndNormalizesEUR`, `TestBuildMinimalXLSX_GeneratesValidWorkbook`, `TestValidateAssetAcquisition`, `TestBuildAssetAcquisitionPayload`, `./internal/routes/...`, `./internal/controller/...`, `go build ./...`) & `middleware-panel` (`TestTemplates -count=1`, `go build ./...`) → **semua PASS (`EXIT 0`)**.

22. **Perbaikan Validasi Material Document pada PO Change (`maxlength=10`)**:
   - Di `executePOChangePipeline` ([po_change.go](middleware/internal/service/po_change.go)) & fallback PO Change ([sync_service.go](middleware/internal/service/sync_service.go)), `ValidatePOChange` sebelumnya memakai `doc.DocumentNo` (nomor PO Maximo 12 karakter seperti `4700000030-2`), sehingga query `API_MATERIAL_DOCUMENT_SRV` ditolak SAP (`maxlength=10`) dan salah diklasifikasi sebagai `error_conn`.
   - Diperbaiki agar memakai `sapPONum` (`poPayload.PurchaseOrder` / `ConvertMaximoPOToSAP`, misal `470030002`) dan mengembalikan HTTP 400 (`error_data`) bila terjadi error facet OData 4xx.
   - **Verifikasi**: `TestExecutePOChangePipeline*`, `TestSyncService_ValidatePOChange_Calculation`, `TestSyncService_ConvertMaximoPOToSAP`, `TestResolveSAPPONumberFromPayload_AvoidsLongMaximoNo` (8/8 **PASS**), `go build ./...` (`EXIT 0`).

23. **Penyelarasan Format `PurchaseOrderItem` Unpadded vs 5-Digit pada Sequence 1–7 PO Change (`po_change.go`)**:
   - Menyamakan URL Sequence 4 (`Post DRG1`), Sequence 5 (`Change PO Item Note`), dan Sequence 6 (`Create PO Item Note`) dengan contoh spec terbaru agar memakai `PurchaseOrderItem` **unpadded** (`1`, `2`, dst) — sedangkan `Delete DRG1` dan `Seq 3 Change PO Harga` tetap memakai **5 digit zero-padded** (`00001`, `00007`).
   - Memastikan `formatPOItemNumbers` menormalkan `itemNum` unpadded secara konsisten (`strconv.Itoa(itemNumInt)`).
   - **Verifikasi**: `TestExecutePOChangePipeline*` (5/5 **PASS**) & `go build ./...` (`EXIT 0`).

24. **Quotation `"I"` pada Pair Balikan `IDR -> USD` Kurs KMK ([finance_service.go](middleware/internal/service/finance_service.go))**:
   - Mengubah baris balikan `IDR -> USD` di `BuildExchangeRatePayloadsWithRule` agar menggunakan `"ExchangeRateQuotation": "I"` (pasangan utama `USD -> IDR` tetap memakai `"D"`).
   - **Verifikasi**: `TestBuildExchangeRate*` & `TestExecuteExchangeRateBatchDocument*` (5/5 **PASS**) dan `go build ./...` (`EXIT 0`).

25. **RICEF 7 (Reimbursement & Business Trip): Partial Re-upload Auto-Skip, Status Sync, Proteksi Hapus, & Edit-Retry Modal ([finance_excel.go](middleware/internal/service/finance_excel.go), [finance_repo.go](middleware/internal/repository/finance_repo.go), [finance_controller.go](middleware/internal/controller/finance_controller.go), [router.go](middleware/internal/routes/router.go), [finance.html](middleware-panel/templates/finance.html))**:
   - `UploadSupplierInvoices` sekarang otomatis melewati (`skipped`) invoice yang sudah `success` / `processing` di SAP saat upload ulang file yang sama, selama masih ada invoice lain yang perlu diproses; tetap menolak jika seluruh isi file sudah sukses atau ada error validasi baris aktif.
   - `ListReimbursementRequestsByBatch` & `GetReimbursementRequestByID` menyinkronkan `effective_status` dengan status tabel `documents` (`SUCCESS`, `FAILED`, `PROCESSING`, `QUEUED`) agar tampilan panel konsisten dengan No. SAP.
   - `DeleteSingleReimbursementRequest` & `DeleteUploadBatch` menolak penghapusan (HTTP 409 `ErrAlreadyPosted`) jika invoice sudah `success` / `processing` di SAP.
   - Menambahkan endpoint `PUT /api/v1/finance/supplier-invoices/:id` (`UpdateSupplierInvoice`) beserta modal Edit & Kirim Ulang di `finance.html` plus info daftar invoice yang di-skip saat upload parsial.
   - **Verifikasi**: `go test ./internal/service ./internal/routes ./internal/repository ./internal/controller -count=1` (`PASS`), `go build ./...` di `middleware` & `middleware-panel` (`EXIT 0`).

26. **Resiliensi DNS Container SAP Client & Verifikasi PO Change Currency + Harga ([dns_dialer.go](middleware/internal/client/dns_dialer.go), [sap_client.go](middleware/internal/client/sap_client.go), [dns_dialer_test.go](middleware/internal/client/dns_dialer_test.go), [po_change_test.go](middleware/internal/service/po_change_test.go))**:
   - Menangani error DNS Docker `dial tcp: lookup my446666-api.s4hana.cloud.sap on 127.0.0.11:53: server misbehaving` pada validasi Material Document / call SAP dengan `resilientDialer` (`DialContext`): retry IPv4-only (`tcp4`) saat DNS error (menghindari query `AAAA` gagal/race pada `127.0.0.11:53`), fallback resolver langsung ke `SAP_DNS_SERVERS` (default `8.8.8.8:53,1.1.1.1:53`), dan cache IP valid terakhir (TTL 15 menit).
   - Menambahkan env `SAP_DNS_SERVERS` di [docker-compose.yml](docker-compose.yml), [docker.yml](docker.yml), dan [.env.example](.env.example).
   - Menambahkan unit test `TestResilientDialer_*` (4/4 **PASS**) serta `TestExecutePOChangePipeline_CurrencyAndPriceChange` (`TestExecutePOChangePipeline*` 6/6 **PASS**), dan `go build ./...` (`EXIT 0`).

27. **Penambahan Field `PurchasingInfoRecordUpdateCode` & `ConditionQuantityUnit` pada PO / PO Change ([model.go](middleware/internal/model/model.go), [sync_service.go](middleware/internal/service/sync_service.go), [po_change.go](middleware/internal/service/po_change.go), [po_change_test.go](middleware/internal/service/po_change_test.go))**:
   - Menambahkan `"PurchasingInfoRecordUpdateCode": ""` (tanpa `omitempty`) pada `SAPGrowPOItem` dan `transformPO` (otomatis ikut di payload Post PO maupun Add PO Item) serta di `Seq 2 Change PO Item (PATCH)`.
   - Menambahkan `"ConditionQuantityUnit"` pada `Seq 3 Change PO Harga (PATCH)` mengambil nilai `PurchaseOrderQuantityUnit` item (fallback ke `OrderPriceUnit`).
   - **Verifikasi**: `TestExecutePOChangePipeline*` + `TestTransformPO_IncludesPurchasingInfoRecordUpdateCode` (`7/7 PASS`), dan `go build ./...` (`EXIT 0`).

28. **Dukungan Kolom DP PO (`dppercent`, `dpreqdate`) & `receiptrefnum` GRN Return/Cancel ([sqlserver.go](middleware/internal/repository/sqlserver.go), [model.go](middleware/internal/model/model.go), [sync_service.go](middleware/internal/service/sync_service.go))**:
   - `extractPO` / `buildExtractPOQuery` membaca kolom `dppercent` dan `dpreqdate` dari `axmxpo` (aman bila kolom opsional tidak ada), dan `transformPO` menormalkan ke `DownPaymentType: "V"`, `DownPaymentPercentageOfTotAmt`, serta `DownPaymentDueDate` (`YYYY-MM-DD`).
   - `extractReceipt` pada `axreceipt` & `axservicereceipt` membaca kolom `receiptrefnum` (bila ada di tabel) serta mendukung deteksi status/issuetype `RETURN`, `VOIDRETURN`, `VOIDRECEIPT`, `CANCEL GR`, `CANCEL`, `CAN`.
   - `transformGRN` & `PushDocumentsToSAP` memprioritaskan `receiptrefnum` untuk validasi/lookup Material Document SAP (`resolveGRNReferenceMatDoc`) baik untuk Return (Movement `122`) maupun Cancel GR (`/Cancel` OData v2).
   - **Verifikasi**: `TestBuildExtractPOQuery*` & `TestBuildMxoutQueueQuery*` (`3/3 PASS`), `TestSyncService_TransformGRN*` & `TestSyncService_TransformPO_DPPercentAndDPReqDate` (`PASS`), dan `go build ./...` (`EXIT 0`).

29. **Fix Tipe Numerik `DownPaymentPercentageOfTotAmt` di Change PO Header ([po_change.go](middleware/internal/service/po_change.go), [po_change_test.go](middleware/internal/service/po_change_test.go))**:
   - Mengubah `headerMap["DownPaymentPercentageOfTotAmt"]` di `executeChangePOHeader` (`Seq 1 Change PO Header`) dari `fmt.Sprintf("%.2f", ...)` (string JSON) menjadi numeric `float64` (`math.Round(...*100)/100`) agar sama seperti payload Post PO (`*float64`).
   - **Verifikasi**: `TestExecuteChangePOHeader_DownPaymentNumericJSON` + `TestExecutePOChangePipeline*` + `TestSyncService_TransformPO*` (`16/16 PASS`), dan `go build ./...` (`EXIT 0`).

30. **Update Logic DP pada Change PO Header (`DownPaymentAmount` & `dppercent = 0 / NULL`) ([po_change.go](middleware/internal/service/po_change.go), [po_change_test.go](middleware/internal/service/po_change_test.go))**:
   - Di `executeChangePOHeader` (`Seq 1 Change PO Header`):
     - Jika `dppercent > 0` (`DownPaymentPercentageOfTotAmt != nil && *DownPaymentPercentageOfTotAmt > 0`): kirim `DocumentCurrency`, `DownPaymentType: "V"`, `DownPaymentPercentageOfTotAmt` (decimal numeric), `DownPaymentDueDate` (bila ada), dan `"DownPaymentAmount": 0`.
     - Jika `dppercent = 0` atau `NULL` (tidak ada / hapus DP): kirim hanya `DocumentCurrency` dan `"DownPaymentType": ""` tanpa menyertakan `DownPaymentPercentageOfTotAmt`, `DownPaymentDueDate`, maupun `DownPaymentAmount`.
   - **Verifikasi**: `TestExecuteChangePOHeader*` + `TestExecutePOChangePipeline*` + `TestSyncService_TransformPO*` (`17/17 PASS`, termasuk `TestExecuteChangePOHeader_ZeroOrNullDownPayment`), dan `go build ./...` (`EXIT 0`).

31. **Filter `transid` Penarikan `MAXIMO_PULL` (`mxout_inter_trans`) di Scheduler & API ([scheduler_config.html](middleware-panel/templates/scheduler_config.html), [sqlserver.go](middleware/internal/repository/sqlserver.go), [module_scheduler.go](middleware/internal/service/module_scheduler.go), [sync_service.go](middleware/internal/service/sync_service.go), [finance_controller.go](middleware/internal/controller/finance_controller.go), [web_controller.go](middleware/internal/controller/web_controller.go))**:
   - Menambahkan input field `transid` pada baris modul `Maximo queue` (`MAXIMO_PULL`) di `scheduler_config.html` (mendukung satu atau beberapa `transid` pisah koma/spasi; menekan `Enter` juga memicu `Run`).
   - Saat klik `Run` dengan `transid` terisi, Panel mengirim `{ "transid": "..." }` ke `POST /api/v1/finance/scheduler/modules/MAXIMO_PULL/run` (juga didukung via query `?transid=...` di `POST/GET /api/v1/trigger/pull`).
   - Query `buildMxoutQueueQueryWithTransIDs` tetap mewajibkan `(ax = 0 OR ax IS NULL)` serta menambahkan `transid IN (...)`, sehingga hanya baris `transid` yang `ax = 0` / `NULL` yang ditarik ke staging dan ditandai `ax = 1`.
   - **Verifikasi**: `TestBuildMxoutQueueQuery_AndParseTableFilters`, `TestModule*`/`TestParseTransIDsInputAndRunValidation`, `internal/controller/...`, `internal/routes/...`, `middleware-panel/controllers/...` (`PASS`), serta `go build ./...` di `middleware` & `middleware-panel` (`EXIT 0`).

32. **Pool & Error Propagation SQL Server `MAXIMO_PULL` ([main.go](middleware/cmd/server/main.go), [sync_service.go](middleware/internal/service/sync_service.go), [module_scheduler.go](middleware/internal/service/module_scheduler.go), [web_controller.go](middleware/internal/controller/web_controller.go))**:
   - Menyetel `SetMaxOpenConns(10)`, `SetMaxIdleConns(5)`, `SetConnMaxIdleTime(2m)`, `SetConnMaxLifetime(15m)` pada `sqlDB` agar koneksi idle/stale tidak memicu `wsarecv` timeout.
   - Menambahkan `PullDataFromSQLServerWithTransIDsResult` (plus 1x retry otomatis pada error jaringan transien `wsarecv`/`EOF`) dan mempropagasikan error ke `ModuleScheduler` (`MAXIMO_PULL`) dan `WebController.TriggerPull` (HTTP `502`).

33. **GRN Dates (`ActualDate` & `TransDate`) + Validasi Net-Zero GR & Cancel GR ([close_period.go](middleware/internal/service/close_period.go), [sync_service.go](middleware/internal/service/sync_service.go), [sqlserver.go](middleware/internal/repository/sqlserver.go))**:
   - `grnDates` menggunakan `ActualDate` untuk `DocumentDate` dan `TransDate` (dilewatkan ke `ResolvePostingDate` Close Period) untuk `PostingDate`.
   - `extractReceipt` & `ExtractDataWithTransIDs` memeriksa pasangan transaksi pada `axreceipt` / `axservicereceipt` yang sama pada `PONum`, `POLineNum`, `TransDate` hingga jam & menit (`YYYY-MM-DD HH:MM`), serta `Qty` berlawanan (`+/-`): pasangan lengkap ditandai `ax = 1` di `mxout_inter_trans` dan di-skip agar tidak ditarik ke PostgreSQL.

34. **Revisi Goods Issue & Stock Adjustment FSD `DJ-MM-ENH-ZME003` ([sqlserver_invstaging.go](middleware/internal/repository/sqlserver_invstaging.go), [finance_inventory.go](middleware/internal/service/finance_inventory.go))**:
   - `ExtractInventoryStaging` menarik dari `dbo.axinvissue` (GI) dan `dbo.axinvtrans` (Stock Adj), ikut mengambil kolom opsional `actualdate`, `linecost`, dan `currencycode`.
   - `GIInputFromStaging`: `DocumentDate` dari `ActualDate` (fallback `TransDate`), `PostingDate` dari `TransDate`, `TotalAmount` dari `abs(LineCost)` (bila 0 tetap fallback ke valuasi SAP agar tidak error), dan untuk `axinvissue` `RETURN` hanya memproses `conditioncode` `NEW` (skip jika terisi selain `NEW`).

35. **Upload PO Outstanding DP & DRG1 (`Template PO DP and TAX.xlsx` / FSD v1.0) ([enhancement.sql](middleware/internal/repository/migrations/enhancement.sql), [po_dp_cond_repo.go](middleware/internal/repository/po_dp_cond_repo.go), [po_dp_condition.go](middleware/internal/service/po_dp_condition.go), [po_outstanding.html](middleware-panel/templates/po_outstanding.html))**:
   - Menambahkan tabel `stg_po_dp_condition_uploads`, template `.xlsx` (`ponum, polinenum, taxcode1, dppercent, dpdate`), parser + validator, endpoint proxy `/api/po-dp-condition/*`, serta tab **Upload PO DP & DRG1** di `po_outstanding.html`.
   - Saat sync: `ConvertMaximoPOToSAP`, jika `dppercent > 0` kirim `PATCH PurchaseOrder` (`DownPaymentType: "V"`, numeric `DownPaymentPercentageOfTotAmt`, `DownPaymentDueDate`, `DownPaymentAmount: 0`), jika `0`/kosong skip PATCH DP; per item cek/hapus `DRG1` existing lalu `POST _PurOrdPricingElement` (`ConditionRateAmount` = angka `taxcode1` atau `0` jika kosong/null).

36. **RICEF 8 & 9 Asset Enrichment + Excel Upload & RICEF 5 Payment Journal Print ([enhancement.sql](middleware/internal/repository/migrations/enhancement.sql), [finance_repo.go](middleware/internal/repository/finance_repo.go), [finance_pull.go](middleware/internal/service/finance_pull.go), [finance_asset_excel.go](middleware/internal/service/finance_asset_excel.go), [finance_payment_print.go](middleware/internal/service/finance_payment_print.go), [finance.html](middleware-panel/templates/finance.html))**:
   - RICEF 9 (`sap_fixed_assets`): tambah `cost_center`, `profit_center`, `plant` dari `$expand=_AccountAssignment,_General` (dengan fallback jika `$expand` ditolak), backfill otomatis ke `asset_acquisitions`, serta endpoint + UI **Download Template & Upload Excel** (`POST CreateMasterFixedAsset` ke SAP menggunakan endpoint `FIXED_ASSET_CREATE`).
   - RICEF 8 (`asset_acquisitions`): tambah kolom `asset_description`, `profit_center`, `cost_center` (auto-fill form, tabel, Print Form, Excel export) + fitur **Upload Excel Parking Asset** (`POST /api/finance/assets/acquisitions/upload` masuk berstatus `PARKED`).
   - RICEF 5 (**Print Payment Journal**): grouping per `PaymentRunDate + PaymentRunID + PayingCompanyCode + HouseBank + HouseBankAccount` (suffix `DocumentNumber` bila >1 rekening), pop-up edit `Description Header`, `Approved by` (hanya `Approved by` yang terisi sesuai spec), dan deskripsi per baris detail, layout cetak 4 baris/halaman + blok tanda tangan sesuai Mapping v.15.
   - **Verifikasi akhir**: `cd middleware; go test -count=1 ./internal/...` (`PASS` semua paket) & `go build ./...` (`EXIT 0`), serta `cd middleware-panel; go test -count=1 ./...` (`PASS`) & `go build ./...` (`EXIT 0`).

37. **Update Menu PO Outstanding (`orderdate >= 2026-01-01`), Kolom `DP Due Date` & `Actual Date PO`, dan Tombol Delete ([enhancement.sql](middleware/internal/repository/migrations/enhancement.sql), [po_outstanding.go](middleware/internal/service/po_outstanding.go), [po_outstanding_repo.go](middleware/internal/repository/po_outstanding_repo.go), [po_dp_cond_repo.go](middleware/internal/repository/po_dp_cond_repo.go), [sync_service.go](middleware/internal/service/sync_service.go), [enhancement_controller.go](middleware/internal/controller/enhancement_controller.go), [po_outstanding.html](middleware-panel/templates/po_outstanding.html), [sidebar.html](middleware-panel/templates/sidebar.html))**:
   - Menghapus constraint DB `ck_po_outstanding_before_2025` (`orderdate < 2025-01-01`) dan mengubah validasi `ParsePOOutstandingFile` ke minimal `2026-01-01` ke atas (`POOutstandingMinDate`).
   - Menambahkan kolom `DP Due Date` (`dp_due_date` -> `DownPaymentDueDate`) dan `Actual Date PO` (`actual_date_po` -> `MaximoPOHeader.ActualDatePO`, dengan opsi injeksi ke SAP via `Default Value` `PO_ACTUAL_DATE_SAP_FIELD`) di template, database, payload, dan tabel UI.
   - Menambahkan endpoint & tombol **Delete** (per baris ikon tempat sampah + bulk **Delete Selected**) pada Tab 1 (`PO Outstanding`) dan Tab 2 (`Upload PO DP & DRG1`) untuk baris `PENDING` / `FAILED`, serta mengubah label menu & sidebar dari `PO Outstanding < 2025` menjadi `PO Outstanding`.
   - **Verifikasi**: `cd middleware; go test -count=1 ./internal/...` (`PASS`) & `go build ./...` (`EXIT 0`), serta `cd middleware-panel; go test -count=1 ./...` (`PASS`) & `go build ./...` (`EXIT 0`).

38. **Viewer SAP Payload JSON di PO Outstanding Tab 1 & Tab 2 ([enhancement.sql](middleware/internal/repository/migrations/enhancement.sql), [po_outstanding_repo.go](middleware/internal/repository/po_outstanding_repo.go), [po_dp_cond_repo.go](middleware/internal/repository/po_dp_cond_repo.go), [po_outstanding.go](middleware/internal/service/po_outstanding.go), [po_dp_condition.go](middleware/internal/service/po_dp_condition.go), [po_outstanding.html](middleware-panel/templates/po_outstanding.html))**:
   - Menambahkan kolom `sap_payload TEXT` di `stg_po_outstanding_legacy` dan `stg_po_dp_condition_uploads` untuk menyimpan JSON exact yang dikirim ke SAP baik saat `SYNCED` maupun `FAILED`.
   - Menambahkan tombol **`JSON SAP`** di bawah pesan error serta tombol **`JSON`** di kolom `Action` pada kedua tab, membuka modal `#sapJsonModal` dengan preview JSON + alert error + tombol `Copy JSON`.
   - **Verifikasi**: `cd middleware; go test -count=1 ./internal/...` (`PASS` semua paket), `go build ./...` (`EXIT 0`), dan `cd middleware-panel; go test -count=1 ./...` + `go build ./...` (`PASS` / `EXIT 0`).

39. **Hardcode Cost Center (`99997`) & Profit Center (`1000`) RICEF 9 ([finance_asset_excel.go](middleware/internal/service/finance_asset_excel.go), [finance_pull.go](middleware/internal/service/finance_pull.go), [finance_asset_excel_test.go](middleware/internal/service/finance_asset_excel_test.go))**:
   - Menetapkan `hardcodedAssetCostCenter = "99997"` dan `hardcodedAssetProfitCenter = "1000"` untuk payload upload `CreateMasterFixedAsset`, penyimpanan ke `sap_fixed_assets`, serta mapping pull `ParseFixedAssets` (dengan `FixedAssetDescription` tetap dari deskripsi aset).
   - Kolom `Cost Center` dan `Profit Center` di Excel RICEF 9 tidak lagi wajib diisi saat upload; unit test & build `middleware` + `middleware-panel` **PASS** (`EXIT 0`).

40. **Penyatuan Alur RICEF 2 (`AXINVISSUE` & `AXINVTRANS`) ke Maximo Queue & Tracking Data ([sqlserver_invstaging.go](middleware/internal/repository/sqlserver_invstaging.go), [sqlserver.go](middleware/internal/repository/sqlserver.go), [sync_service.go](middleware/internal/service/sync_service.go), [postgres.go](middleware/internal/repository/postgres.go), [module_scheduler.go](middleware/internal/service/module_scheduler.go), [main.go](middleware/cmd/server/main.go), [dashboard.html](middleware-panel/templates/dashboard.html))**:
   - Menarik `AXINVISSUE` (`JOURNAL_GI`) dan `AXINVTRANS` (`JOURNAL_ADJ`) langsung dari `mxout_inter_trans` melalui `MAXIMO_PULL` (`extractInventoryQueue`, mendukung mode Auto/Realtime/Manual dan filter `transid` tanpa batas lookback 7 hari) dan otomatis menandai `ax = 1`.
   - Menambahkan `transformInventoryJournal` di `SyncService.transformByDocType` + `PreviewTransform` (lookup Valuation Class, mapping GL/Cost Center, budget lock, serta build envelope SOAP `JournalEntryBulkCreateRequest`); jika transform gagal (bukan `SKIPPED` aturan FSD/out-of-scope), dokumen tetap masuk Tracking Data sebagai `error_data` dengan `error_message` dan otomatis ditransform ulang saat di-retry di `PushDocumentsToSAPFiltered`.
   - Menghapus modul scheduler terpisah `INVENTORY_JOURNAL` (termasuk cleanup barisnya di `integration_module_schedules`), menambahkan seed `AXINVISSUE`/`AXINVTRANS` di `table_api_mappings`, serta merapikan tampilan/edit XML SOAP di modal Tracking Data ([dashboard.html](middleware-panel/templates/dashboard.html)); unit test & build `middleware` + `middleware-panel` **PASS** (`CODES:0,0,0,0`).

41. **Draft SOAP Payload & SAP Response Info untuk `JOURNAL_GI` / `JOURNAL_ADJ` Saat Error Transform ([sap_client.go](middleware/internal/client/sap_client.go), [postgres.go](middleware/internal/repository/postgres.go), [sync_service.go](middleware/internal/service/sync_service.go), [dashboard.html](middleware-panel/templates/dashboard.html))**:
   - Menambahkan `SAPValuationLookupError` di `GetProductValuation` agar URL target `to_Valuation`, HTTP status, dan body respons SAP tetap tersimpan.
   - Menambahkan `buildDraftJournalSOAPForError` dan `buildInventoryTransformErrorResponse` serta `sap_response` di `UpsertCoreDocument` sehingga saat transform/lookup gagal (seperti `ValuationClass not found`), Tab 2 (`Sent to SAP`) dan Tab 3 (`SAP response`) di Tracking Data tetap terisi seperti PO/GRN, sementara `hasResolvedJournalSOAPEnvelope` memastikan Retry tetap me-resolve ulang sebelum kirim ke SAP.
   - Memperbaiki warna tampilan XML SOAP di `.json-viewer` pada [dashboard.html](middleware-panel/templates/dashboard.html) (mengganti class `text-dark` pada background gelap menjadi `renderXmlOrText` warna `#E2E8F0` / tag `#38BDF8`); unit test & build `middleware` + `middleware-panel` **PASS** (`CODES:0,0`).

42. **Default `<CreatedByUser>CC0000000002</CreatedByUser>` pada SOAP Journal Entry ([finance_service.go](middleware/internal/service/finance_service.go), [.env.example](middleware/.env.example), [finance_ricef_md_test.go](middleware/internal/service/finance_ricef_md_test.go))**:
   - Mengubah `CreatedByUser` di `BuildJournalEntrySOAP` dari `os.Getenv("FIN_JE_CREATED_BY_USER")` menjadi `envOr("FIN_JE_CREATED_BY_USER", "CC0000000002")` (dan mengisi contoh default di `.env.example`) sehingga `<CreatedByUser>CC0000000002</CreatedByUser>` otomatis muncul setelah `<DocumentHeaderText>`; `cd middleware; go test -count=1 ./internal/...; go build ./...` **PASS** (`CODES:0,0`).

43. **PO Status `CAN`/`CLOSE`, Update GI & Stock Adj (`AVGCSTADJ`/`RECBALADJ`, `<Material>` & `<DocumentItemText>` Akun Inventory), serta Header `CorrespncExternalReference` PO Outstanding ([sqlserver.go](middleware/internal/repository/sqlserver.go), [po_change.go](middleware/internal/service/po_change.go), [sync_service.go](middleware/internal/service/sync_service.go), [finance_inventory.go](middleware/internal/service/finance_inventory.go), [finance_service.go](middleware/internal/service/finance_service.go), [model.go](middleware/internal/model/model.go), [finance.go](middleware/internal/model/finance.go), [default_values.go](middleware/internal/repository/default_values.go), [finance_excel.go](middleware/internal/service/finance_excel.go))**:
   - **PO `CAN` & `CLOSE`**: `extractPO` kini menerima status `APPR`, `CAN`, dan `CLOSE` untuk semua `revisionnum` (menghapus blokir `revisionnum > 0 && status != APPR` yang men-skip `CAN` rev 1) dan memetakan `CAN`/`CLOSE` ke `PO_CHANGE`; `TransformPO` mengisi `_PurchaseOrderItem[].IsCompletelyDelivered = true` untuk `CAN` & `CLOSE`; `executePOChangePipeline` mengeksekusi penutupan item `IsCompletelyDelivered = true` untuk `CAN` & `CLOSE` tanpa terblokir validasi GR aktif.
   - **GI & Stock Adj**: Default `FIN_ADJ_TRANSTYPES` diset menjadi `AVGCSTADJ,RECBALADJ` (mengizinkan `AVGCSTADJ` saat `quantity=0` dan `linecost!=0`), serta mengisi `<DocumentItemText>` = `quantity` dan `<Material>` = `itemnum` hanya pada item GL akun `InventoryPostingGL` di SOAP XML & draft preview.
   - **PO Outstanding `Actual Date PO`**: Menambahkan field header `CorrespncExternalReference` pada `SAPGrowPOPayload`, menyetel default `PO_ACTUAL_DATE_SAP_FIELD` = `"CorrespncExternalReference"` (beserta migrasi nilai kosong di `EnsureDefaultValues`), dan menambah fallback format tanggal `MM/DD/YYYY` di `parseFlexibleDate`.

44. **Penambahan Kolom `currency` & Pengiriman `DocumentCurrency` di Upload PO DP & DRG1 ([enhancement.sql](middleware/internal/repository/migrations/enhancement.sql), [po_dp_cond_repo.go](middleware/internal/repository/po_dp_cond_repo.go), [po_dp_condition.go](middleware/internal/service/po_dp_condition.go), [po_outstanding.html](middleware-panel/templates/po_outstanding.html), [po_dp_condition_test.go](middleware/internal/service/po_dp_condition_test.go))**:
   - Menambahkan kolom `currency VARCHAR(10)` di tabel `stg_po_dp_condition_uploads` + repo `PODPConditionLine`, template `Template PO DP and TAX.xlsx` (`ponum, polinenum, taxcode1, dppercent, dpdate, currency` dengan alias `currencycode`/`documentcurrency`), validasi wajib saat `dppercent > 0` & konsistensi per PO, serta tampilan kolom `Currency` pada Tab `Upload PO DP & DRG1` di `po_outstanding.html`.
   - Memperbarui `sendPODPCondition` untuk menyertakan `"DocumentCurrency"` pada payload `PATCH DP Header` (`DownPaymentType`, numeric `DownPaymentPercentageOfTotAmt`, `DownPaymentDueDate`, `DownPaymentAmount: 0`, `DocumentCurrency`) agar SAP tidak menolak HTTP 400.

45. **Perbaikan XML GI/Stock Adj, Print Payment Journal, File Bank `BTMU` & `BTMU_V2`, Logic Maximo GL/Invoice, serta Multi-Kategori `gl_document_types` ([finance_service.go](middleware/internal/service/finance_service.go), [sync_service.go](middleware/internal/service/sync_service.go), [finance_bankfile.go](middleware/internal/service/finance_bankfile.go), [finance_maximo.go](middleware/internal/service/finance_maximo.go), [sqlserver_mxinvoice.go](middleware/internal/repository/sqlserver_mxinvoice.go), [gl_document_type_repo.go](middleware/internal/repository/gl_document_type_repo.go), [maximo_export_repo.go](middleware/internal/repository/maximo_export_repo.go), [finance_repo.go](middleware/internal/repository/finance_repo.go), [master_usage.go](middleware/internal/repository/master_usage.go), [default_values.go](middleware/internal/repository/default_values.go), [finance_controller.go](middleware/internal/controller/finance_controller.go), [finance.html](middleware-panel/templates/finance.html))**:
   - **GI & Stock Adjustment XML**: Mengosongkan `ItemText` (`<DocumentItemText>` omitted) pada baris akun CostCenter (`GoodsIssueGL` & `StockAdjGL` +/-) di `DetermineJournalEntryFromGIOrAdj` & `buildDraftJournalSOAPForError`, sehingga `<DocumentItemText>` dan `<Material>` hanya muncul di item `InventoryPostingGL`.
   - **Print Payment Journal (RICEF 5)**: Menghapus sisipan baris kosong sebelum `Ledger` di `finance.html` sehingga baris Vendor + Ledger disusun berurutan rapat lalu dibagi per 4 baris/halaman (mis. 2 Vendor + 1 Ledger -> 3 terisi + 1 kosong; 4 Vendor + 1 Ledger -> 2 halaman).
   - **`BTMU` CSV & `BTMU_V2` TXT**: Menghapus leading `;` di `BuildBTMUFile`, menambah `BuildBTMUV2File` (31 kolom dikutip ganda koma, format `.txt`, akun default `FIN_BTMU_V2_ACCOUNT=51005110000015546`, nama 15 char, bank 30 char, clearing 2 digit `03`, email kol 30), serta menambah kolom status `is_generated_btmu_v2`/`generated_btmu_v2_at` dan tombol `BTMU_V2` + badge `BTMUV2` di Panel.
   - **GL Line Item -> Maximo (`BuildMxInvoiceFromGL`)**: `ITEMNUM` Invoice mengambil `raw->>'Product'` (untuk GJ = `NULL` via `nullString`), `LINETYPE` = `ITEM` untuk material prefix `<= 91` (`91-`) dan `SERVICE` untuk `>= 92` (atau kosong), `SITEID` & `POSITEID` konversi `ProfitCenter` (`1000 -> JKT`, `2000 -> BTNG`), `BUDGETNUM` = `"BC" + year`, `INVOICELINENUM` GJ dari nomor item SAP asli, serta `VENDOR = "VND-JOURNAL"` pada GJ.
   - **Multi-Kategori `gl_document_types`**: Mengubah PK menjadi `(code, category)` agar kode `RE` bisa terdaftar di `journal` dan `invoice` sekaligus, dengan routing otomatis berdasarkan keberadaan `Supplier` pada dokumen (`supplier <> ''` -> Non-PO Invoice / `INVOICE`; semua baris tanpa `supplier` -> Journal / `JOURNAL`) di `ListGLDocumentsForExport` & `ListGLDocumentHeaders`.

46. **Update Print Form RICEF 5 (Payment Journal) & RICEF 8 (Asset Acquisition) ([finance.html](middleware-panel/templates/finance.html))**:
   - **Shared Journal Print Helper (`openJournalPrintWindow`)**: Menyatukan renderer cetak A4 Landscape untuk Payment Journal dan Asset Acquisition dengan `JOURNAL_PRINT_LINES_PER_PAGE = 12` baris/halaman tanpa baris kosong tambahan (`empty-row`), margin `8mm 10mm`, Total di akhir halaman terakhir, serta blok tanda tangan (`Prepared by / Checked by / Reviewed by / Approved by`) dan `Date Entry / Acknowledged Receipt` tampil di setiap halaman/form.
   - **Print Asset Acquisition (RICEF 8)**: Menambah modal `#modalAssetPrint` untuk input manual `Description` Header & detail baris (`buildAssetPrintForm`), memformat layout persis sesuai `BPI-FSD Form Asset Acquisition v.3.docx` (`Asset Acquisition`, `BPI-IFRIC`, `Asset Posting`, Line 1 `Asset` debit `master_fixed_asset-fixed_asset-cost_center-profit_center`, Line 2 `Ledger` credit `offsetting_account-cost_center-profit_center`, `Posted` Yes/No & `Posted on` `DD/MM/YYYY HH:MM`), serta tetap menandai `POST /assets/acquisitions/{id}/print` saat dicetak.

47. **Kosongkan `<DocumentReferenceID>` GI/Stock Adj & Hapus Validasi Duplikat Kirim Ulang Jurnal ke SAP ([finance_service.go](middleware/internal/service/finance_service.go), [sync_service.go](middleware/internal/service/sync_service.go), [postgres.go](middleware/internal/repository/postgres.go), [finance_ricef_md_test.go](middleware/internal/service/finance_ricef_md_test.go))**:
   - **`<DocumentReferenceID>` Kosong (Sesuai FSD)**: Mengubah `BuildJournalEntrySOAP` agar mengosongkan `<DocumentReferenceID></DocumentReferenceID>` untuk dokumen `WL` (Goods Issue / Return) dan `WA` (Stock Adjustment), tidak lagi diisi `GI-/ADJ-<matusetransid>`.
   - **Tanpa Validasi Duplikat Saat Kirim Ulang Jurnal**: Mengecualikan `JOURNAL_GI` & `JOURNAL_ADJ` dari pengecekan `IsAlreadyPosted` di `TransformStagingToCore`, mengizinkan reset ke `pending` (`is_sent = FALSE`) di `UpsertCoreDocument`, dan mengecualikan `WL`/`WA` dari `ErrAlreadyPosted` di `CreateJournalEntry` agar pengiriman ulang jurnal tetap terkirim ke SAP tanpa `[SKIP]`.

48. **Urutan Pull `mxout_inter_trans`, Perbaikan Update `ax = 1` Grouping GRN, & Dependency Gate Push SAP ([sqlserver.go](middleware/internal/repository/sqlserver.go), [postgres.go](middleware/internal/repository/postgres.go), [sync_service.go](middleware/internal/service/sync_service.go), [module_scheduler.go](middleware/internal/service/module_scheduler.go), [sqlserver_test.go](middleware/internal/repository/sqlserver_test.go), [module_scheduler_test.go](middleware/internal/service/module_scheduler_test.go))**:
   - **Urutan Pull `mxout_inter_trans` (`Vendor & Item -> PO -> GRN -> GI / Stock Adj`)**: Mengubah `buildMxoutQueueQueryWithCursor` dari `ORDER BY transid DESC` menjadi prioritas tier (`AXVENDOR`/`AXITEM` = 1, `AXMXPO` = 2, `AXRECEIPT`/`AXSERVICERECEIPT` = 3, `AXINVISSUE`/`AXINVTRANS` = 4, lainnya = 9) lalu `transid ASC`, dengan pagination cursor `(priority, transid)` serta tetap memakai whitelist `PULL_ONLY_TABLES` / `PULL_IGNORE_TABLES`.
   - **Perbaikan `ax = 1` Grouping GR by `GRNUMBER`**: Menambah `QueueIfaceTbName`, `MarkProcessedBatch` dengan pencocokan alias tabel case-insensitive (`ifaceTableAliases`: `AXSERVICERECEIPT`/`SERVICERECEIPT`, `AXRECEIPT`/`RECEIPT`/`MATRECTRANS`, dll.), deduplikasi `AssociatedTransIDs`, normalisasi `issuetype` pada `queryMulti` di `extractReceipt`, dan log `[WARN]` jika `MarkProcessedBatch` gagal.
   - **Dependency Gate & Downstream Kick (`PUSH_*`)**: Menambah `checkPushDependency`, `DeferPendingDocument`, `FindActivePendingDependency`, dan `FindBlockingGRNForItem` agar `PO` menunggu `Vendor`/`Item`, `GRN` menunggu `PO` (serta cancel/return menunggu receipt), dan `GI`/`Stock Adj` menunggu `Item`/`GRN` yang masih `pending`/`processing` atau `error_conn` dengan `retry_count < 5` (jika sudah `error_data` atau mentok `error_conn >= 5x`, hilir tetap lanjut); serta `OnDocFinished` -> `notifyDownstream` membangunkan modul hilir begitu modul hulu selesai.
   - **Filter Tanggal Minimum Pull (`PULL_MIN_DATE`)**: Menambah `ParsePullMinDate`, `detectMxoutDateSpecs`, dan `appendMxoutMinDateClause` pada `sqlserver.go`, mengekspos `pull_min_date` di `SystemConnectionsResponse` ([web_controller.go](middleware/internal/controller/web_controller.go)), serta mengaktifkan sementara `PULL_MIN_DATE=2026-08-01` di [middleware/.env](middleware/.env) (data sebelum `2026-08-01` dibiarkan `ax = 0` di `mxout_inter_trans` sehingga bisa ditarik kapan pun nilai ENV diubah/dikosongkan).

49. **Perbaikan Config Item `ITEM_TYPE` (`Service` -> `STDSERVICE`), Fallback `GetMaterialConfigSAPValue`, & Auto-Refresh Payload `ITEM` ([postgres.go](middleware/internal/repository/postgres.go), [sync_service.go](middleware/internal/service/sync_service.go), [finance_repo.go](middleware/internal/repository/finance_repo.go), [default_values.go](middleware/internal/repository/default_values.go), [schema.sql](middleware/database/schema.sql), [update_master_data.sql](middleware/update_master_data.sql), [material_mapping.html](middleware-panel/templates/material_mapping.html), [sync_service_test.go](middleware/internal/service/sync_service_test.go))**:
   - **Akar Masalah Error SAP (`ProductType` = `'STDSERVICE'`)**: `GetMaterialConfigSAPValue` sebelumnya mengembalikan nilai mentah `maximoValue` (`"STDSERVICE"`, `"S-LAC"`) dengan `err = nil` saat mapping tidak ditemukan di `material_config_mappings`, sehingga `transformItem` langsung mengirim `ProductType='STDSERVICE'` ke SAP dan cabang fallback (`SERVICE`, `ROH`, default `ZITM`/`3000`) tidak pernah terpanggil; selain itu tombol Retry mengirim `sap_payload` lama tanpa re-transformasi.
   - **Perbaikan Lookup & Transform**: Mengubah `GetMaterialConfigSAPValue` agar mengembalikan `""` bila tidak ada mapping aktif, menambah helper `isServiceItemType` (`SERVICE` / `STDSERVICE` -> `PRODUCT_SERVICE_TYPE` = `ZSVC`) di `transformItem`, dan menambah `refreshItemPayloadOnPush` di `PushDocumentsToSAPFiltered` agar dokumen `ITEM`/`PRODUCT` yang `sap_payload`-nya terlanjur menyimpan `ProductType` mentah/invalid (`>4` char atau sama dengan `ITEMTYPE`/`ITEMGROUPID` mentah) otomatis di-rebuild & disimpan sebelum dikirim ke SAP.
   - **Sinkronisasi Master Data Lokal & Server**: Memperbarui seed [schema.sql](middleware/database/schema.sql), [update_master_data.sql](middleware/update_master_data.sql), [material_mapping.html](middleware-panel/templates/material_mapping.html), DB lokal `bpi_middleware_db` (ID 272: `ITEM_TYPE` `Service` -> `STDSERVICE` -> `ZSVC`; `TOOL` -> `ZITM`; ID 5: `STOCK_TYPE` `Non-stock` -> `Non Stock` -> `ZNST`), serta menambah migrasi idempoten satu kali `seedMaterialConfigSTDSERVICE` (`seed_history` key `material_config_stdservice_v1`) & `seedMaterialConfigMaximoValues` (`seed_history` key `material_config_maximo_values_v1`) di `MigrateFinance`.
   - **Normalisasi `stocktype` & `itemtype` Real Maximo (`Non Stock`, `TOOL`, `[NULL]`)**: Memperbarui `extractItem` ([sqlserver.go](middleware/internal/repository/sqlserver.go)) memakai `ISNULL(NULLIF(LTRIM(RTRIM(...)), ''), ...)` agar nilai `NULL`/spasi kosong ter-default ke `ITEM` / `STOCK`; memperbarui `GetMaterialConfigSAPValue` untuk `STOCK_TYPE` agar mencocokkan tanpa spasi/strip (`Non Stock` == `Non-stock`); menambah `isNonStockType` fallback -> `ZNST` serta pengecekan `ProductGroup` di `refreshItemPayloadOnPush` ([sync_service.go](middleware/internal/service/sync_service.go)).

50. **Perbaikan & Kelengkapan Filter Tabel Seluruh Form Panel ([dashboard.html](middleware-panel/templates/dashboard.html), [dashboard_repo.go](middleware-panel/repository/dashboard_repo.go), [recon_account_mapping.html](middleware-panel/templates/recon_account_mapping.html), [bp_group_mapping.html](middleware-panel/templates/bp_group_mapping.html), [vendor_master.html](middleware-panel/templates/vendor_master.html), [material_mapping.html](middleware-panel/templates/material_mapping.html), [uom_mapping.html](middleware-panel/templates/uom_mapping.html), [default_values.html](middleware-panel/templates/default_values.html), [finance.html](middleware-panel/templates/finance.html), [finance_repo.go](middleware/internal/repository/finance_repo.go), [po_outstanding.html](middleware-panel/templates/po_outstanding.html), [po_outstanding_repo.go](middleware/internal/repository/po_outstanding_repo.go), [po_dp_cond_repo.go](middleware/internal/repository/po_dp_cond_repo.go), [exchange_rate_repo.go](middleware-panel/repository/exchange_rate_repo.go))**:
   - **Recon & Mapping Master**: Memperbaiki `filterTable()` di `recon_account_mapping.html` & `bp_group_mapping.html` agar mencari seluruh kolom data (`textContent`, termasuk SAP BP Grouping & deskripsi akun yang sebelumnya terlewat), mereset `currentPage = 1` saat filter CIP di `vendor_master.html`, serta memakai `textContent` & nilai awal input di `material_mapping.html`, `uom_mapping.html`, dan `default_values.html`.
   - **Tracking Data (`dashboard.html`, `dashboard_repo.go`)**: Mereset `page = 1` saat submit `#filterForm`, menambah listener `select2:clear` di `#statusSelect` & `#docTypeSelect`, melakukan trim & pencarian `sap_document_no`, membuat filter `doc_type` case-insensitive, dan menyelaraskan filter `error_conn`/`error_data` dengan `status` aktual.
   - **Finance & Master Lainnya**: Auto-reload `#formGL` saat mengubah Category/Doc Type/Tanggal + memperluas SQL search `ListGLLineItems`, `ListGLDocumentHeaders`, dan `ListPaymentProposals` (Supplier Name, Reference, Header Text, `BELNR`); memperluas search `tblKurs`; menambahkan filter/search bar pada `tblInvoice` (Reimbursement), `tblReimbMap`, `tblAcq` (Parked Assets), `tblAssets` (Fixed Assets), dan `tblMxExports` (Write history); serta melengkapi kolom search di `po_outstanding_repo.go`, `po_dp_cond_repo.go`, dan `exchange_rate_repo.go` + event `search` di `po_outstanding.html`.

---

## 4. Status Verifikasi & Testing

- **Middleware Core Tests**:
  - `cd middleware; go test ./...` $\rightarrow$ **100% PASS** (`client`, `controller`, `repository`, `routes`, `service`).
  - `cd middleware; go build ./...` $\rightarrow$ **100% PASS**.
- **Middleware Panel Tests**:
  - `cd middleware-panel; go test ./...` $\rightarrow$ **100% PASS** (`main`, `controllers`, `repository`).
  - `cd middleware-panel; go build ./...` $\rightarrow$ **100% PASS**.

51. **Adjust BTMU_V2 TXT Format to `AX-BTMU-Generate_Text_File-1_12_2026 (A).txt` (14 Des 2026)**:
  - `middleware/internal/service/finance_bankfile.go`:
    - Mengekstrak helper `btmuDebitAccount(currency)` (memakai `FIN_BTMU_BRANCH` + currency + `FIN_BTMU_ACCOUNT_TYPE` + `FIN_BTMU_ACCOUNT`, menghasilkan e.g. `3665IDRCUA5100015546`) agar dipakai bersama oleh `BuildBTMUFile` dan `BuildBTMUV2File`.
    - Mengubah `BuildBTMUV2File` dari 31 kolom (`51005110000015546IDR`) menjadi 30 kolom dikutip ganda dipisah koma sesuai contoh terbaru (`3665IDRCUA5100015546` di kolom 1, 10 kolom kosong di kolom 19–28, `row.email` tetap di kolom 29 bila ada atau `""` bila kosong, dan `""` di kolom 30).
  - `middleware/internal/repository/default_values.go`: Menghapus default key `FIN_BTMU_V2_ACCOUNT` yang sudah tidak terpakai.
  - `middleware/internal/service/finance_ricef_md_test.go`: Memperbarui `TestBuildBTMUV2File_MatchesSample` memverifikasi 30 kolom baik tanpa email (`1_12_2026 (A)`) maupun dengan email di kolom 29.
  - Verifikasi: `cd middleware; go test -count=1 ./internal/service ./internal/repository ./internal/controller` dan `go build ./...` lulus (`test=0 build=0`).

52. **Close Period Service (`AXServiceReceipt` only), PO `CorrespncInternalReference`, & Vendor Payload WHT (15 Des 2026)**:
  - **Close Period Service (`AXServiceReceipt` only)**:
    - `middleware/internal/repository/sqlserver.go` (`extractReceipt`) & `middleware/internal/model/model.go` (`MaximoReceiptHeader`): menyisipkan `"IFACETBNAME"` (`axservicereceipt` / `axreceipt` / `MATRECTRANS`) ke payload GRN.
    - `middleware/internal/service/close_period.go` & `sync_service.go` (`transformGRNWithDocType`, `isServiceReceiptSource`): aturan Close Period kini hanya diterapkan jika sumber dokumen adalah `AXServiceReceipt` (`AXReceipt` tetap memakai `TransDate`/`ActualDate` tanpa digeser bulan tutup).
    - `middleware-panel/templates/close_period.html`: memperbarui keterangan halaman agar mengacu ke `AXServiceReceipt` (bukan `AXReceipt`).
  - **PO `CorrespncInternalReference`**:
    - `middleware/internal/model/model.go` (`SAPGrowPOPayload`), `middleware/internal/service/sync_service.go` (`transformPO`, `firstPOItemTaxCode`), & `middleware/internal/service/po_change.go` (`executeChangePOHeader`): mengisi `CorrespncInternalReference` di header PO dari `TAXCODE1` line item 1 (maks 12 karakter, `omitempty` bila kosong) serta ikut mengirimkannya pada Seq 1 Header `PO_CHANGE`.
  - **Vendor Payload Update**:
    - `middleware/internal/model/model.go`, `middleware/internal/repository/default_values.go`, & `middleware/internal/service/sync_service.go` (`transformVendor`): mengubah `CompanyCode` menjadi `"1000"`, `PurchasingOrganization` menjadi `"BPI"` (termasuk auto-migrasi nilai legacy `5110` di `sap_default_values`), serta menambahkan `to_SupplierWithHoldingTax` (`WithholdingTaxType` `"15"`, `"21"`, `"22"`, `"23"`, `"26"`, `"42"` dengan `IsWithholdingTaxSubject: true`).
    - `middleware-panel/templates/dashboard.html`: menambahkan `"to_SupplierWithHoldingTax"` ke daftar urutan JSON viewer.
  - Verifikasi: `go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes` dan `go build ./...` di `middleware`, serta `go test -count=1 ./...` dan `go build ./...` di `middleware-panel` lulus (`mw_test=0 targeted=0 mw_build=0 panel_test=0 panel_build=0`; `TestInspectDoc*` di-skip karena memerlukan PostgreSQL lokal aktif, dan test integrasi DB yang membutuhkan `TEST_DATABASE_URL` ikut menyesuaikan environment tanpa DB).

53. **LDAP Authentication, Auto-Provisioning Role `guest`, & User Access Update (15 Des 2026)**:
  - **LDAP Client & Config (`middleware-panel/config/ldap.go`)**:
    - Integrasi `github.com/go-ldap/ldap/v3` (vendored via `go mod vendor`) untuk autentikasi Active Directory / LDAP dengan seluruh env `LDAP_*` (`LDAP_ENABLED`, `LDAP_HOST`, `LDAP_PORT`, `LDAP_USE_SSL`, `LDAP_USE_TLS`, `LDAP_TIMEOUT`, `LDAP_BIND_DN`, `LDAP_BIND_PASSWORD`, `LDAP_BASE_DN`, `LDAP_ACCOUNT_SUFFIX`, `LDAP_DIRECT_BIND`, `LDAP_ACCOUNT_ATTRIBUTE`, `LDAP_UPN_ATTRIBUTE`, `LDAP_EMAIL_ATTRIBUTE`, `LDAP_NAME_ATTRIBUTE`, `LDAP_DEFAULT_ROLE`, `LDAP_ADMIN_ACCOUNTS`, `LDAP_ALLOW_LOCAL_LOGIN`).
    - Mendukung direct bind (`email`/`UPN` atau `<username>@<suffix>`) maupun service-bind + search + user DN bind, serta lookup atribut user di `LDAP_BASE_DN`.
  - **Auto-Provisioning & Role Management (`middleware-panel/models/user.go`, `repository/user_repo.go`, `repository/auth_repo.go`, `controllers/auth_controller.go`, `middleware/database/schema.sql`)**:
    - Menambahkan kolom `auth_source` (`local`/`ldap`), memperluas panjang `username` ke `varchar(100)`, serta menambahkan `GetByUsernameOrEmail` dan dukungan role `guest` (`allowed_menus = "dashboard"`).
    - Saat user LDAP login pertama kali: otomatis di-insert ke tabel `users` dengan `role = guest` (`LDAP_DEFAULT_ROLE`) atau `admin` jika cocok dengan `LDAP_ADMIN_ACCOUNTS`, tanpa menyimpan password LDAP plaintext.
    - Saat login berikutnya: password tetap diverifikasi via LDAP, status `is_active` dicek, dan `role` / `allowed_menus` yang sudah diubah admin di User Access Management tetap dipertahankan.
    - `LDAP_ALLOW_LOCAL_LOGIN=false` memblokir fallback login lokal saat LDAP aktif.
  - **UI & Env (`middleware-panel/templates/login.html`, `templates/users.html`, `static/css/pages/users.css`, `middleware-panel/.env`, `middleware-panel/.env.example`, `.env.example`, `docker-compose.yml`)**:
    - Update form login agar menerima `Email or Username`, badge `LDAP` & role `Guest` + opsi ubah role/menu di `/users`, serta konfigurasi env LDAP (`192.168.214.100:389`, `OU=PTBPI,DC=ptbpi,DC=co,DC=id`).
  - Verifikasi: `cd middleware-panel; go test -mod=vendor -count=1 -v ./...` (`middleware-panel`, `config`, `controllers`, `repository`) dan `go build -mod=vendor -o NUL .` lulus 100% (mock LDAP client digunakan pada unit test tanpa koneksi live ke server LDAP).

54. **RICEF 8 `ExchangeRateDate`, Vendor `PaymentTerms: "Z030"`, Item `ProductOldID`, & RICEF 5 MUFG v1/v2 Fix (16 Des 2026)**:
  - **RICEF 8 `ExchangeRateDate`**:
    - `middleware/internal/model/finance.go`, `middleware/internal/repository/migrations/finance.sql`, `middleware/internal/repository/finance_repo.go`, `middleware/internal/service/finance_service.go`, & `middleware/internal/service/finance_asset_excel.go`: menambahkan field `exchange_rate_date` / `ExchangeRateDate` di tabel `asset_acquisitions` (termasuk auto-alter column saat startup), validasi, edit, ekspor/impor Excel, serta payload `SAPAssetAcquisitionPayload` ke SAP (`ExchangeRateDate`).
    - `middleware-panel/templates/finance.html`: menambahkan input tanggal `Exchange Rate Date` di form Asset Parking (`#formAsset`), sinkronisasi pada mode Edit/View, dan menampilkannya di modal preview & halaman cetak Print Form (`openJournalPrintWindow`).
  - **Vendor Payload Hardcode (`Outbound Master Data Vendor`)**:
    - `middleware/internal/model/model.go`, `middleware/internal/repository/default_values.go` (`BP_PAYMENT_TERMS`), & `middleware/internal/service/sync_service.go` (`transformVendor`): menambahkan `"PaymentTerms": "Z030"` pada `to_SupplierCompany` dan `to_SupplierPurchasingOrg`, serta memastikan fallback hardcode untuk `BusinessPartnerCategory` (`"2"`), `FormOfAddress` (`"0003"`), `to_BusinessPartnerRole` (`FLVN00`, `FLVN01`), `Country` (`"ID"`), dan `Language` (`"EN"`).
  - **Item Master `ProductOldID`**:
    - `middleware/internal/model/model.go` (`SAPProductPayload`) & `middleware/internal/service/sync_service.go` (`transformItem`): menambahkan field `"ProductOldID"` berisi nilai `ValuationClass` hasil mapping.
  - **RICEF 5 Bank File MUFG v1 & v2 (`BuildBTMUFile`, `BuildBTMUV2File`)**:
    - `middleware/internal/service/finance_bankfile.go` & `middleware/internal/repository/default_values.go`:
      - Kolom 1 (`btmuDebitAccount`): memakai `3665` (IDR) / `3655` (USD) + currency + `CUA` + nomor rekening MUFG dari field `"BankAccount"` payment proposal (tanda `-` dihapus, misal `"510-0015546"` $\rightarrow$ `"3665IDRCUA5100015546"`), dengan fallback `FIN_BTMU_ACCOUNT` serta migrasi nilai legacy `5100`/`5110000015546` di `sap_default_values`.
      - Kolom 4: di-hardcode `"Domestic"` (menghapus override `"Book Transfer"` / `"Foreign Remittance"`).
      - Kolom 11 (`resolveVendorBankName`): memprioritaskan nama bank dari tabel Golang (`vendor_bank_accounts.bank_name` matching nomor rekening/default, lalu `employee_vendor_mappings.bank_key` / `account_holder`) sebelum fallback ke payload SAP.
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes` dan `go build -o NUL ./...` serta `cd middleware-panel; go test -mod=vendor -count=1 ./...` dan `go build -mod=vendor -o NUL .` lulus 100% (`exit code 0`).

55. **Login Flow Update: Cek Tabel `users` Lokal Dulu Baru LDAP & Fallback (16 Des 2026)**:
  - `middleware-panel/repository/auth_repo.go` (`CheckLoginViaAPI`):
    - Mengecek tabel `users` lebih dulu: jika user ditemukan dan `auth_source != "ldap"` (misal `admin` atau user lokal biasa), langsung verifikasi password dari tabel `users` tanpa menembak LDAP (mencegah error timeout saat server LDAP `192.168.214.100:389` tidak terjangkau dari lokal).
    - Jika user bertipe `ldap` atau belum ada di tabel `users`, sistem mengautentikasi ke LDAP (auto-insert sebagai `guest` / `admin`), dan jika LDAP gagal karena server timeout/unreachable (`ErrLDAPUnavailable`) atau `LDAP_ALLOW_LOCAL_LOGIN=true`, tetap fallback ke autentikasi lokal.
  - `middleware-panel/.env`: mengubah `LDAP_ALLOW_LOCAL_LOGIN=true`.
  - Verifikasi: `cd middleware-panel; go test -mod=vendor -count=1 -v ./...` dan `go build -mod=vendor -o NUL .` lulus 100%.

56. **RICEF 5 MUFG/BTMU v1 (`.csv`) & v2 (`.txt`) Bank Name Prioritas Account Holder (16 Des 2026)**:
  - `middleware/internal/service/finance_bankfile.go` (`resolveVendorBankName`):
    - Memperbaiki urutan prioritas kolom 11 (nama bank) agar mengambil kolom **Account Holder** dari tabel vendor lebih dulu (`vendor_bank_accounts.bank_account_holder_name` -> `employee_vendor_mappings.account_holder`), baru fallback ke `bank_name` / `bank_number` / `bank_key`. Sebelumnya `b.BankName` (mis. `PT. BANK MANDIRI (PERSERO) TBK`) lebih dulu diprioritaskan daripada `b.BankAccountHolderName` (`PT. BANK MANDIRI`).
  - `middleware/internal/service/finance_ricef_md_test.go` (`TestBuildBTMU_UsesHouseAccountDomesticAndGolangBankTable`): memperbarui test skenario `VND-0004"` (`PT. BANK MANDIRI`) untuk memverifikasi output `BuildBTMUFile` (`.csv`) dan `BuildBTMUV2File` (`.txt`).
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes` dan `go build -o NUL ./...` lulus 100% (`exit code 0`).

57. **Vendor SAP Payload Update: `PaymentTerms` ke `Z021` & Hapus WHT (22 Des 2026)**:
  - `middleware/internal/model/model.go`: menghapus field `ToSupplierWithHoldingTax` dari `SAPSupplierCompany` serta struct `SAPSupplierWithHoldingTax`.
  - `middleware/internal/repository/default_values.go`: mengubah seed `BP_PAYMENT_TERMS` dari `Z030` ke `Z021` (termasuk auto-migrasi nilai legacy `Z030` di `sap_default_values`), serta menghapus seed `BP_WITHHOLDING_TAX_TYPES` (dan membersihkannya dari `sap_default_values`).
  - `middleware/internal/service/sync_service.go`: memperbarui `transformVendor` (`resolveVendorPaymentTerms` default `Z021` termasuk memetakan `Z030` ke `Z021`, dan tanpa `to_SupplierWithHoldingTax`), serta menambahkan `refreshVendorPayloadOnPush` untuk membersihkan payload vendor `PENDING`/`FAILED` lama saat push/retry ke SAP.
  - `middleware/internal/service/sync_service_test.go`: memperbarui `TestSyncService_TransformVendor_Structure` dan menambahkan `TestSyncService_RefreshVendorPayloadOnPush`.
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes` dan `go build -o NUL ./...` lulus 100% (`exit code 0`).

58. **RICEF 5 UI/Naming `BTMU` -> `MUFG` & `MUFG_V2`, serta `PayeeBankAccount + BankControlKey` (22 Des 2026)**:
  - `middleware-panel/templates/finance.html`: mengubah tombol (`MUFG file`, `MUFG_V2`), badge kolom Bank file (`MUFG`, `MUFG_V2`), dan logika JS ekstensi `.csv`/`.txt` di `finBankFile` sambil tetap membaca flag DB kompatibel `is_generated_btmu*`.
  - `middleware/internal/controller/finance_controller.go` & `middleware/internal/repository/finance_repo.go`: mengubah canonical bank menjadi `MUFG` dan `MUFG_V2` (tetap menerima alias `BTMU`, `BTMU_V2`, `BTMUV2`), sehingga file download bernama `MUFG-Generate_Text_File-...csv` dan `MUFG_V2-Generate_Text_File-...txt`.
  - `middleware/internal/service/finance_bankfile.go` & `middleware/internal/repository/default_values.go`: rename `BuildBTMUFile`/`BuildBTMUV2File` -> `BuildMUFGFile`/`BuildMUFGV2File` dan helper terkait, update deskripsi `MUFG_V2` (key `FIN_BTMU_*` & kolom DB tetap dipertahankan), serta menambahkan penggabungan `PayeeBankAccount + BankControlKey` dari `vendor_bank_accounts` khusus file MUFG (kolom 13, mis. `9000013181210` + `22` = `900001318121022`; tetap `9000013181210` bila control key kosong/`-`/`null`; BRI tidak diubah).
  - `middleware/internal/service/finance_ricef_md_test.go`: memperbarui test `MUFG`/`MUFG_V2` dan menambah skenario `BankControlKey` terisi (`22`) maupun `null`.
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes`, `go build -o NUL ./...`, serta `cd middleware-panel; go test -mod=vendor -count=1 ./...`, `go build -mod=vendor -o NUL .` lulus 100% (`exit code 0`).

59. **Live Service Folder (`live-service/`) & Dev/Live Hardening (`APP_ENV`, Guards, Clean Master Seed) (25 Des 2026)**:
  - **`middleware/` Hardening**:
    - `middleware/cmd/server/main.go` & `main_test.go`: menambahkan `APP_ENV` (`dev` default, `live` via `.env.<APP_ENV>` -> `.env`) dan fail-fast guard saat `APP_ENV=live` (tolak `SAP_BASE_URL` kosong/`MOCK`, `SQL_CONN_STRING` kosong, `ENGINE_API_KEY` kosong, atau `PG_CONN_STRING` mengarah ke `bpi_middleware_db`).
    - `middleware/internal/repository/migrations/finance.sql`: menghapus sample UAT (`VND-0009`/`VND-0061` & 7 sample `sap_gl_line_items`) agar tidak otomatis masuk ke DB Live.
    - `middleware/internal/service/module_scheduler.go` & `module_scheduler_test.go`: menambahkan `SCHEDULER_DEFAULT_MODE=MANUAL` agar initial seed di DB Live mulai dengan mode `MANUAL`.
    - `middleware/internal/service/finance_sapenv.go`, `internal/repository/postgres.go`, `finance_repo.go`: mendukung `*` dan host dari `SAP_BASE_URL` di `FIN_SAP_ALLOWED_HOSTS` serta sinkronisasi `configs['sap_base_url']` saat update SAP environment.
    - `middleware/.env.example`: dokumentasi `APP_ENV`, `SCHEDULER_DEFAULT_MODE`, dan `FIN_SAP_ALLOWED_HOSTS`.
  - **`middleware-panel/` Hardening**:
    - `middleware-panel/config/database.go`, `database_test.go`, `main.go`, `routes/router.go`, `router_test.go`: menambahkan loader `.env.<APP_ENV>` -> `.env`, fail-fast guard saat `APP_ENV=live` (`DB_NAME != bpi_middleware_db`, `ENGINE_API_KEY` & `SESSION_SECRET` wajib terisi), serta `envHTMLRender` untuk menginjeksi `AppEnv` dan `ActiveDBName` ke seluruh template.
    - `middleware-panel/repository/auth_repo.go` & `auth_repo_test.go`: menghapus backdoor login hardcoded `"admin"`/`"admin123"`.
    - `middleware-panel/templates/sidebar.html`, `login.html`, `static/css/ui-kit.css`, `.env.example`: menambahkan badge environment (`DEV / UAT` vs `LIVE PRODUCTION`) beserta nama DB aktif.
  - **Standalone Live Kit (`live-service/`) & `.gitignore`**:
    - Membuat `live-service/docker-compose.yml` (container/volume/network terisolasi, port default `5433/8086/8092`, `APP_ENV=live`, `SCHEDULER_DEFAULT_MODE=MANUAL`), `live-service/.env.example`, `live-service/README.md`.
    - Membuat `live-service/initdb/01_schema.sql`, `02_finance.sql`, dan `03_master_seed.sql` (bersih dari transaksi UAT, dummy `employee_vendor_mappings`/`vendor_bank_accounts`/`sap_fixed_assets`, dan `op_test`; berisi rule mapping bersih dari Dev DB serta `integration_module_schedules` mode `MANUAL` dan `asset_acq_doc_seq` di `1`).
    - Membuat `live-service/scripts/sync-from-dev.{ps1,sh}` dan `backup-live-db.{ps1,sh}`, lalu menjalankan `sync-from-dev.ps1` untuk mengisi `live-service/app/` tanpa `.env`/`.log`/`*.exe`.
  - Verifikasi: `middleware` (`go test -count=1 -skip "TestInspectDoc" ./cmd/server ./internal/service ./internal/repository ./internal/controller ./internal/routes` & `go build ./...`), `middleware-panel` (`go test -count=1 ./...` & `go build -mod=vendor ./...`), `live-service/app/{middleware,middleware-panel}` (`go build -mod=vendor ./...`), `docker compose -f live-service/docker-compose.yml config -q`, serta dry-run SQL ke `bpi_live_dryrun` (`ON_ERROR_STOP=1`, lalu drop) semuanya lulus (`exit code 0`).

60. **Update Master Data `gl_document_types` (Invoice & GJ BPI v2) (28 Des 2026)**:
  - `middleware/internal/repository/gl_document_type_repo.go` & `gl_document_type_repo_test.go`: menambahkan `seedGLDocumentTypesBPIV2` yang digate `seed_history` (`seed_key = 'gl_document_types_bpi_v2'`) untuk mendaftarkan 14 tipe dokumen G/L (4 `invoice`: `RE`, `ZB`, `RT`, `VR`; 10 `journal`: `AC`, `SA`, `SJ`, `VC`, `RE`, `ZB`, `RT`, `VR`, `VA`, `VJ`) serta mempertahankan `KR`.
  - `live-service/initdb/03_master_seed.sql`: memperbarui section `-- 5. gl_document_types` (15 baris termasuk `KR`) dan menambah `'gl_document_types_bpi_v2'` di `-- 11. seed_history` (6 baris), lalu sinkron ulang `live-service/app/` via `sync-from-dev.ps1`.
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/repository ./internal/service ./internal/controller`, `go build ./...`, `go build -mod=vendor ./...` di `live-service/app/middleware`, dan dry-run SQL (`01_schema.sql`, `02_finance.sql`, `03_master_seed.sql` ke `bpi_live_dryrun` lalu drop) lulus semua (`exit code 0`).

61. **Seeding Master Data UOM (43 Baris) & Valuation Class Non-Merah (`Valuation Class NEW`) (28 Des 2026)**:
  - `middleware/internal/repository/finance_repo.go` & `master_seed_test.go`:
    - Menambahkan `seedUOMMappingsMasterV2` (`seed_key = 'uom_mappings_bpi_v2'`) berisi seluruh 43 UOM dari sheet `UoM` termasuk 8 UOM baru (`MONTH->MON`, `VISIT->VST`, `PRS->PRS`, `DAY->DAY`, `SAM->SAM`, `TIM->TIM`, `BAR->BAR`, `HOURS->HR`).
    - Menambahkan `seedMaterialConfigValuationClassNew` (`seed_key = 'material_config_valclass_new_v1'`) untuk menambah 5 `ITEM_GROUP` non-merah dari sheet `Valuation Class NEW` (`FA-001->A001` dengan `inventory_posting_gl=121110`, `IN-02->N002`, `IN-13->N013`, `PP-01->P-01`, `PP-02->P-02` dengan `inventory_posting_gl=116002`) serta memperbaiki `IN-01` dari `3000` ke `N001`.
  - `middleware/database/schema.sql`, `middleware/update_master_data.sql`, & `live-service/initdb/03_master_seed.sql`: menambahkan 8 UOM baru, 5 `ITEM_GROUP` baru, memperbaiki `IN-01 -> N001`, dan menambah `uom_mappings_bpi_v2` & `material_config_valclass_new_v1` ke `seed_history`, lalu sinkron ke `live-service/app/` via `sync-from-dev.ps1`.
  - DB Dev (`localhost:5432`, `bpi_middleware_db`) sudah di-update langsung (`uom_mappings = 43`, `ITEM_GROUP = 273`, `IN-01 = N001`); DB Live (`bpi-postgres-live`, Docker Desktop saat ini `Stopped` / port `5433` otentikasi berbeda) akan otomatis ter-seed saat `middleware` Live start/restart via `MigrateFinance`, atau via `03_master_seed.sql` untuk init fresh.
  - Verifikasi: `cd middleware; go test -count=1 -skip "TestInspectDoc" ./internal/service ./internal/repository ./internal/controller ./internal/routes` dan `go build -o NUL ./...` lulus 100% (`exit code 0`).
62. **Bypass `PULL_MIN_DATE` Saat Filter Manual `transid` (29 Des 2026)**:
  - `middleware/internal/repository/sqlserver.go` & `sqlserver_test.go`: Mengubah `buildMxoutQueueQueryFull` dan `ExtractDataWithTransIDs` agar saat `transIDs` diisi (filter `transid` manual dari UI Scheduler, mis. `transid = 1148119` `AXITEM` bertanggal `2022-11-02`), filter `PULL_MIN_DATE` otomatis di-bypass; pull normal tanpa filter `transid` tetap menerapkan `PULL_MIN_DATE`.
  - Sinkron `live-service/app/` via `live-service/scripts/sync-from-dev.ps1`.
  - Verifikasi: `go test -count=1 ./internal/repository -run "TestParsePullMinDateAndQueueDateFilter|TestBuildMxout"` (`ok 2.024s`) dan `go build -o NUL ./...` (`exit 0`).

63. **Dynamic Engine Port / URL untuk Swagger OpenAPI di Panel Live & Dev (30 Des 2026)**:
  - `middleware-panel/routes/router.go` & `router_test.go`: menambahkan `resolveEnginePort` & `resolveEnginePublicURL` di `enrichTemplateMap` untuk menginjeksi `EnginePort` (otomatis `8086` dari `MIDDLEWARE_API_URL` / `MIDDLEWARE_PORT` pada Live, `8085` pada Dev) dan `EnginePublicURL` (opsional via `MIDDLEWARE_PUBLIC_URL`) ke semua template.
  - `middleware-panel/templates/sidebar.html`, `sap_endpoints.html`, & `exchange_rates.html`: mengganti port hardcoded `:8085` / `/swagger/index.html` dengan `{{ .EnginePort }}` / `{{ .EnginePublicURL }}` agar link Swagger OpenAPI, Swagger REST, dan endpoint Exchange Rate otomatis mengarah ke Live (`:8086`) saat berjalan di Live.
  - `live-service/docker-compose.yml`: meneruskan `MIDDLEWARE_PORT: ${MIDDLEWARE_PORT:-8086}` ke container `middleware-panel`, lalu sinkron ulang `live-service/app/` via `sync-from-dev.ps1`.
  - Verifikasi: `cd middleware-panel; go test -mod=vendor -count=1 ./...`, `go build -mod=vendor -o NUL .`, dan `cd live-service/app/middleware-panel; go build -mod=vendor -o NUL .` lulus 100% (`exit code 0`).

64. **Dukungan Host Live SAP `my448516-api.s4hana.cloud.sap` & Kejelasan Status Password di Panel (30 Des 2026)**:
  - `middleware/internal/service/finance_sapenv.go` & `finance_ricef_md_test.go`: menambahkan `my448516-api.s4hana.cloud.sap` ke daftar default `FIN_SAP_ALLOWED_HOSTS` beserta unit test di `TestNormalizeSAPBaseURL`.
  - `middleware-panel/templates/sap_endpoints.html`: menambahkan tombol Quick pick `my448516 (Live Production)` serta menampilkan `(env fallback)` / `(not set - env fallback)` saat `username` atau `password` di tabel `sap_endpoints` masih kosong agar tidak menyesatkan dengan mask `••••••••`.
  - `live-service/.env`: memperbarui `SAP_BASE_URL=https://my448516-api.s4hana.cloud.sap` dan mengaktifkan `FIN_SAP_ALLOWED_HOSTS=my448516-api.s4hana.cloud.sap,my446666-api.s4hana.cloud.sap`, lalu sinkron ke `live-service/app/` via `sync-from-dev.ps1`.
  - Verifikasi: `go test ./internal/service -run TestNormalizeSAPBaseURL`, `go build ./cmd/server`, serta `cd middleware-panel; go test ./...` & `go build .` lulus (`exit code 0`).

65. **Swagger `ApiKeyAuth` (`X-API-Key`) di Live `:8086`, Opsional `ENGINE_API_KEY` di Live, & Diagnostik Handshake SAP (30 Des 2026)**:
  - `middleware/cmd/server/main.go`, `docs/{docs.go,swagger.json,swagger.yaml}`, `internal/routes/{router.go,router_test.go}`: menambahkan `securityDefinitions.ApiKeyAuth` (`header: X-API-Key`), global `security`, serta `ginSwagger.PersistAuthorization(true)` agar Swagger UI `:8086` punya tombol **Authorize** bila `ENGINE_API_KEY` digunakan.
  - `middleware/cmd/server/{main.go,main_test.go}`, `middleware-panel/config/{database.go,database_test.go}`, `live-service/{.env,.env.example}`: melepas guard wajib `ENGINE_API_KEY` pada `APP_ENV=live` dan mengosongkan `ENGINE_API_KEY=` di template `.env` Live agar server private (akses via VPN) langsung sama seperti Dev tanpa `401: API key missing or invalid`.
  - `middleware/internal/controller/web_controller.go` & `internal/client/sap_client.go`: menampilkan target `base_url` dan `effectiveUser` di pesan error/response `TestSAPEndpoint`, men-trim whitespace/CRLF pada kredensial SAP, dan mereset cookie jar `httpFor(username)` ketika handshake mengembalikan non-2xx.
  - Sinkron ulang ke `live-service/app/` via `sync-from-dev.ps1` dan verifikasi test & build.

66. **Update Master Data Finance Tab Reimbursement V1.1 (Dev & Live) (31 Des 2026)**:
  - `middleware/internal/repository/finance_mapping_repo.go`: memperbarui `DefaultReimbursementMappings` mengikuti `MainAccount Mapping Rmb & BT new V1.1` (sheet `New GL`): `Club Membership` CIP (`515019`/`10131`), `Club Membership - Register` CIP (`515019`/`10131`), `Domestic` (`CIP`: `515027`/`19102`, `NON_CIP`: `615027`/`19202`), dan `International` (`CIP`: `515027`/`19102`, `NON_CIP`: `615027`/`19202`), dengan `seed_key = 'reimbursement_gl_mappings_v1_1_new'` agar otomatis ter-upsert pada startup Dev & Live saat Docker berjalan.
  - `live-service/initdb/03_master_seed.sql`: memperbarui section `-- 4. reimbursement_gl_mappings` dan menambahkan `reimbursement_gl_mappings_v1_1_new` ke `seed_history` untuk fresh Live initdb.
  - `middleware-panel/templates/finance.html`, `middleware/internal/service/finance_talenta_test.go`, & `middleware/internal/repository/master_seed_test.go`: memperbarui label versi UI dan test validasi V1.1.

67. **Dynamic Scheduler per Modul (Detik, Menit, Jam, Harian, Mingguan, Bulanan, & Cron) (31 Des 2026)**:
  - `middleware/internal/repository/module_schedule_repo.go` & `live-service/initdb/{02_finance.sql,03_master_seed.sql}`: menambah kolom dinamis (`schedule_type`, `interval_value`, `interval_unit`, `run_time`, `weekly_days`, `monthly_days`, `cron_expr`) ke `integration_module_schedules` dengan backfill otomatis dari `interval_minutes`.
  - `middleware/internal/service/{schedule_calc.go,module_scheduler.go,module_scheduler_test.go}` & `internal/controller/finance_controller.go`: menambahkan validator & kalkulator `ComputeNextRun` (interval `SECONDS`/`MINUTES`/`HOURS`/`DAYS`/`WEEKS`/`MONTHS`, `DAILY`, `WEEKLY`, `MONTHLY` termasuk `L`, serta `CRON` 5-field & 6-field dengan detik), serta mengubah ticker `ModuleScheduler.Start` ke resolusi 1 detik.
  - `middleware-panel/templates/scheduler_config.html` & `static/css/pages/scheduler_config.css`: merombak tabel Scheduler menjadi dinamis (dropdown tipe jadwal, unit waktu, weekday toggle pills, Monthly date picker modal 1–31/Last, preset cron cepat, serta tampilan jam dengan detik).
  - Sinkron ke `live-service/app/` via `sync-from-dev.ps1` dan verifikasi unit test + vendor build (`middleware` & `middleware-panel`).

---

## 5. Rencana & Task Selanjutnya

1. **Live Simulation & End-to-End Test**:
   - Simulasi posting transaksi Goods Issue (DocType `WL`) via endpoint `/api/v1/finance/goods-issue-adjustment`.
   - Simulasi posting transaksi Stock Adjustment surplus dan defisit (DocType `WA`).
   - Verifikasi log integrasi SOAP di tabel `integration_logs`.
2. **Monitoring & Dispatching**:
   - Memastikan scheduler SOAP berjalan normal dan memantau antrean dokumen di Web Panel.

---
*Generated automatically by Antigravity Session Memory System.*
