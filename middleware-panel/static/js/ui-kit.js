/* =========================================================
   UI Kit Panel (dimuat dari template "sidebar" di semua halaman):
   1. Semua <select> mendapat autocomplete saat diketik + tombol lookup (popup daftar nilai).
      <select> asli tetap ada (tersembunyi) sehingga form, onchange, dan kode lama tetap jalan.
      Lewati dengan atribut data-no-lookup.
   2. Pesan error panjang / berisi JSON SAP diringkas, detail lengkap di popup.
   3. Sidebar menjadi off-canvas di layar kecil; tabel otomatis bisa di-scroll horizontal.
   ========================================================= */
(function () {
    'use strict';

    const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    const norm = v => String(v ?? '').toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g, '').trim();
    let uid = 0;

    // ------------------------------------------------------------------
    // 1. Lookup & autocomplete untuk <select>
    // ------------------------------------------------------------------
    const nativeValue = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value');
    const nativeIndex = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'selectedIndex');
    // Kode lama sering mengubah select.value / selectedIndex langsung (tanpa event): tampilan ikut disinkronkan.
    Object.defineProperty(HTMLSelectElement.prototype, 'value', {
        configurable: true, enumerable: true,
        get() { return nativeValue.get.call(this); },
        set(v) { nativeValue.set.call(this, v); if (this._lk) this._lk.queueSync(); }
    });
    Object.defineProperty(HTMLSelectElement.prototype, 'selectedIndex', {
        configurable: true, enumerable: true,
        get() { return nativeIndex.get.call(this); },
        set(v) { nativeIndex.set.call(this, v); if (this._lk) this._lk.queueSync(); }
    });

    function skipSelect(sel) {
        return sel._lk || sel.multiple || sel.hasAttribute('data-no-lookup') || sel.closest('[data-no-lookup]') ||
            sel.classList.contains('select2-hidden-accessible') || (sel.size && sel.size > 1);
    }

    function fieldLabel(sel) {
        if (sel.id) {
            const l = document.querySelector(`label[for="${CSS.escape(sel.id)}"]`);
            if (l && l.textContent.trim()) return l.textContent.trim();
        }
        const box = sel.closest('.col, [class*="col-"], .mb-3, .mb-2, .form-group, td, th');
        const l = box && box.querySelector('label, .form-label');
        if (l && l.textContent.trim()) return l.textContent.trim();
        const ph = sel.options[0];
        if (ph && ph.value === '' && ph.textContent.trim()) return ph.textContent.trim();
        return sel.getAttribute('aria-label') || sel.name || 'Pilih nilai';
    }

    function optionsOf(sel) {
        return Array.from(sel.options)
            .filter(o => !o.hidden && (!o.disabled || o.selected))
            .map(o => ({
                value: o.value,
                label: (o.textContent || '').trim() || o.value,
                group: o.parentElement && o.parentElement.tagName === 'OPTGROUP' ? o.parentElement.label : '',
                el: o
            }));
    }

    function highlight(text, q) {
        if (!q) return esc(text);
        const i = norm(text).indexOf(q);
        if (i < 0) return esc(text);
        return esc(text.slice(0, i)) + '<mark>' + esc(text.slice(i, i + q.length)) + '</mark>' + esc(text.slice(i + q.length));
    }

    function codeHint(o) {
        if (!o.value || norm(o.label).includes(norm(o.value))) return '';
        return o.value;
    }

    let openMenu = null;
    function closeMenus() { if (openMenu) openMenu.close(false); }

    function enhance(sel) {
        if (skipSelect(sel)) return;
        const wrap = document.createElement('div');
        const sm = sel.classList.contains('form-select-sm') || !!sel.closest('.input-group-sm');
        wrap.className = 'lk-wrap' + (sm ? ' lk-sm' : '');
        // Lebar / kelas tata letak milik select dipindah ke wrapper.
        // Tombol lookup memakan ~34px: lebar inline select ditambah agar teks pilihan tidak terpotong.
        ['maxWidth', 'flex', 'flexGrow'].forEach(p => { if (sel.style[p]) wrap.style[p] = sel.style[p]; });
        ['width', 'minWidth'].forEach(p => { if (sel.style[p]) wrap.style[p] = 'calc(' + sel.style[p] + ' + 34px)'; });
        sel.classList.forEach(c => { if (!/^form-(select|control)/.test(c) && !/^is-(in)?valid$/.test(c)) wrap.classList.add(c); });

        const input = document.createElement('input');
        input.type = 'text';
        input.className = 'form-control lk-input' + (sm ? ' form-control-sm' : '');
        input.autocomplete = 'off';
        input.spellcheck = false;
        input.id = (sel.id ? sel.id : 'lksel' + (++uid)) + '__lk';
        input.setAttribute('role', 'combobox');
        input.setAttribute('aria-autocomplete', 'list');
        input.setAttribute('aria-expanded', 'false');
        const first = sel.options[0];
        input.placeholder = (first && first.value === '' && first.textContent.trim()) || 'Ketik untuk mencari...';
        if (sel.title) input.title = sel.title;

        const clearBtn = document.createElement('button');
        clearBtn.type = 'button';
        clearBtn.className = 'lk-clear';
        clearBtn.tabIndex = -1;
        clearBtn.title = 'Kosongkan';
        clearBtn.innerHTML = '&times;';

        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn lk-btn' + (sm ? ' btn-sm' : '');
        btn.title = 'Lihat daftar nilai';
        btn.setAttribute('aria-label', 'Lihat daftar nilai');
        btn.innerHTML = '<i class="bi bi-search"></i>';

        sel.parentNode.insertBefore(wrap, sel);
        wrap.appendChild(input);
        wrap.appendChild(clearBtn);
        wrap.appendChild(btn);
        wrap.appendChild(sel);
        sel.classList.add('lk-native');
        sel.tabIndex = -1;
        sel.setAttribute('aria-hidden', 'true');
        if (sel.id) {
            document.querySelectorAll(`label[for="${CSS.escape(sel.id)}"]`).forEach(l => { l.htmlFor = input.id; });
        }

        let syncQueued = false;
        const hasEmpty = () => Array.from(sel.options).some(o => o.value === '');
        const currentLabel = () => {
            const o = sel.options[nativeIndex.get.call(sel)];
            return o ? ((o.textContent || '').trim()) : '';
        };
        const sync = () => {
            syncQueued = false;
            const o = sel.options[nativeIndex.get.call(sel)];
            const isPlaceholder = !o || (o.value === '' && o === sel.options[0] && o.textContent.trim() === input.placeholder);
            if (document.activeElement !== input || !menu.isOpen()) input.value = isPlaceholder ? '' : currentLabel();
            wrap.classList.toggle('lk-has-value', hasEmpty() && nativeValue.get.call(sel) !== '' && !sel.disabled);
            input.disabled = sel.disabled;
            wrap.classList.toggle('lk-disabled', sel.disabled);
            input.required = false;
        };
        const queueSync = () => { if (!syncQueued) { syncQueued = true; Promise.resolve().then(sync); } };

        const choose = (opt, fire = true) => {
            input.classList.remove('is-invalid');
            if (!opt) return;
            const changed = nativeValue.get.call(sel) !== opt.value || !opt.el.selected;
            opt.el.selected = true;
            sync();
            if (changed && fire) {
                sel.dispatchEvent(new Event('input', { bubbles: true }));
                sel.dispatchEvent(new Event('change', { bubbles: true }));
            }
        };

        // ---- dropdown autocomplete ----
        const menu = (() => {
            let el = null, items = [], active = -1, open = false;
            const render = q => {
                const nq = norm(q);
                const all = optionsOf(sel);
                items = nq ? all.filter(o => norm(o.label).includes(nq) || norm(o.value).includes(nq) || norm(o.group).includes(nq)) : all;
                const cur = nativeValue.get.call(sel);
                active = items.findIndex(o => o.value === cur);
                if (nq && active < 0 && items.length) active = 0;
                el.innerHTML = items.length
                    ? items.map((o, i) => `<div class="lk-item${i === active ? ' active' : ''}${o.value === cur ? ' selected' : ''}" data-i="${i}" role="option"><span>${highlight(o.label, nq)}${o.group ? ` <small>${esc(o.group)}</small>` : ''}</span>${codeHint(o) ? `<small>${esc(codeHint(o))}</small>` : ''}</div>`).join('')
                    : '<div class="lk-empty">Tidak ada nilai yang cocok</div>';
                scrollActive();
            };
            const place = () => {
                if (!el) return;
                const r = input.getBoundingClientRect();
                const below = window.innerHeight - r.bottom;
                el.style.minWidth = Math.max(r.width + 36, 180) + 'px';
                el.style.left = Math.max(4, Math.min(r.left, window.innerWidth - el.offsetWidth - 4)) + 'px';
                if (below < 200 && r.top > below) { el.style.top = ''; el.style.bottom = (window.innerHeight - r.top + 2) + 'px'; }
                else { el.style.bottom = ''; el.style.top = (r.bottom + 2) + 'px'; }
            };
            const scrollActive = () => {
                const a = el && el.querySelector('.lk-item.active');
                if (a) a.scrollIntoView({ block: 'nearest' });
            };
            const api = {
                isOpen: () => open,
                open(q) {
                    if (sel.disabled) return;
                    if (openMenu && openMenu !== api) openMenu.close(false);
                    if (!el) {
                        el = document.createElement('div');
                        el.className = 'lk-menu';
                        el.setAttribute('role', 'listbox');
                        el.addEventListener('mousedown', e => e.preventDefault());
                        el.addEventListener('click', e => {
                            const it = e.target.closest('.lk-item');
                            if (!it) return;
                            choose(items[+it.dataset.i]);
                            api.close(false);
                        });
                    }
                    document.body.appendChild(el);
                    open = true;
                    openMenu = api;
                    input.setAttribute('aria-expanded', 'true');
                    render(q || '');
                    place();
                },
                close(revert) {
                    if (!open) return;
                    open = false;
                    if (openMenu === api) openMenu = null;
                    input.setAttribute('aria-expanded', 'false');
                    if (el && el.parentNode) el.parentNode.removeChild(el);
                    if (revert) sync();
                },
                filter(q) { if (!open) api.open(q); else { render(q); place(); } },
                move(d) {
                    if (!items.length) return;
                    active = (active + d + items.length) % items.length;
                    el.querySelectorAll('.lk-item').forEach((n, i) => n.classList.toggle('active', i === active));
                    scrollActive();
                },
                pick() { if (open && active >= 0 && items[active]) { choose(items[active]); api.close(false); return true; } return false; },
                place
            };
            return api;
        })();

        input.addEventListener('focus', () => { input.select(); });
        input.addEventListener('click', () => { if (!menu.isOpen()) menu.open(''); });
        input.addEventListener('input', () => menu.filter(input.value));
        input.addEventListener('keydown', e => {
            switch (e.key) {
                case 'ArrowDown': e.preventDefault(); if (!menu.isOpen()) menu.open(''); else menu.move(1); break;
                case 'ArrowUp': e.preventDefault(); if (!menu.isOpen()) menu.open(''); else menu.move(-1); break;
                case 'Enter': if (menu.isOpen()) { e.preventDefault(); menu.pick(); } break;
                case 'Escape': if (menu.isOpen()) { e.preventDefault(); e.stopPropagation(); menu.close(true); } break;
                case 'Tab': if (menu.isOpen() && input.value !== currentLabel()) menu.pick(); menu.close(true); break;
                case 'F4': e.preventDefault(); openLookup(lk); break;
            }
        });
        input.addEventListener('blur', () => {
            setTimeout(() => {
                if (document.activeElement === input) return;
                const typed = norm(input.value);
                if (typed && typed !== norm(currentLabel())) {
                    const exact = optionsOf(sel).find(o => norm(o.label) === typed || norm(o.value) === typed);
                    if (exact) choose(exact);
                }
                menu.close(true);
            }, 120);
        });
        btn.addEventListener('click', () => openLookup(lk));
        clearBtn.addEventListener('click', () => {
            const empty = optionsOf(sel).find(o => o.value === '');
            if (empty) choose(empty);
            input.focus();
        });

        sel.addEventListener('change', queueSync);
        sel.addEventListener('invalid', () => { input.classList.add('is-invalid'); input.focus(); });
        if (sel.form) sel.form.addEventListener('reset', () => setTimeout(sync, 0));
        new MutationObserver(queueSync).observe(sel, { childList: true, subtree: true, attributes: true, attributeFilter: ['disabled', 'selected', 'label'] });

        const lk = { sel, input, wrap, choose, sync, queueSync, label: () => fieldLabel(sel) };
        sel._lk = lk;
        sync();
    }

    // ---- popup lookup ----
    let lkModal = null, lkCurrent = null;
    function ensureLookupModal() {
        if (lkModal) return lkModal;
        const div = document.createElement('div');
        div.className = 'modal fade';
        div.id = 'lkModal';
        div.tabIndex = -1;
        div.innerHTML = `
            <div class="modal-dialog modal-dialog-centered modal-dialog-scrollable">
                <div class="modal-content border-0 shadow-lg rounded-4">
                    <div class="modal-header py-2 px-3">
                        <h6 class="modal-title fw-bold"><i class="bi bi-list-ul text-primary me-2"></i><span class="lk-modal-title">Pilih nilai</span></h6>
                        <button type="button" class="btn-close" data-bs-dismiss="modal" aria-label="Tutup"></button>
                    </div>
                    <div class="modal-body p-3">
                        <div class="input-group input-group-sm mb-2">
                            <span class="input-group-text bg-white"><i class="bi bi-search"></i></span>
                            <input type="text" class="form-control lk-modal-search" placeholder="Cari nilai..." autocomplete="off">
                        </div>
                        <div class="small text-muted mb-2 lk-modal-count"></div>
                        <div class="list-group lk-modal-list"></div>
                    </div>
                </div>
            </div>`;
        document.body.appendChild(div);
        const search = div.querySelector('.lk-modal-search');
        const list = div.querySelector('.lk-modal-list');
        const count = div.querySelector('.lk-modal-count');
        let shown = [];
        const render = () => {
            if (!lkCurrent) return;
            const q = norm(search.value);
            const all = optionsOf(lkCurrent.sel);
            shown = q ? all.filter(o => norm(o.label).includes(q) || norm(o.value).includes(q) || norm(o.group).includes(q)) : all;
            const cur = nativeValue.get.call(lkCurrent.sel);
            count.textContent = `${shown.length} dari ${all.length} nilai`;
            list.innerHTML = shown.length
                ? shown.map((o, i) => `<button type="button" class="list-group-item list-group-item-action${o.value === cur ? ' selected' : ''}" data-i="${i}"><span>${highlight(o.label, q)}${o.group ? ` <small>${esc(o.group)}</small>` : ''}</span>${codeHint(o) ? `<small>${esc(codeHint(o))}</small>` : ''}</button>`).join('')
                : '<div class="text-center text-muted small py-4">Tidak ada nilai yang cocok</div>';
        };
        search.addEventListener('input', render);
        search.addEventListener('keydown', e => {
            if (e.key === 'Enter') { e.preventDefault(); if (shown[0]) pick(shown[0]); }
        });
        const pick = o => {
            const target = lkCurrent;
            bootstrap.Modal.getOrCreateInstance(div).hide();
            if (target) { target.choose(o); setTimeout(() => target.input.focus(), 200); }
        };
        list.addEventListener('click', e => {
            const b = e.target.closest('[data-i]');
            if (b) pick(shown[+b.dataset.i]);
        });
        div.addEventListener('shown.bs.modal', () => {
            search.focus();
            const s = list.querySelector('.selected');
            if (s) s.scrollIntoView({ block: 'center' });
        });
        lkModal = { el: div, search, render, title: div.querySelector('.lk-modal-title') };
        return lkModal;
    }

    function openLookup(lk) {
        if (lk.sel.disabled || typeof bootstrap === 'undefined') return;
        closeMenus();
        const m = ensureLookupModal();
        lkCurrent = lk;
        m.title.textContent = lk.label();
        m.search.value = '';
        m.render();
        bootstrap.Modal.getOrCreateInstance(m.el).show();
    }

    window.addEventListener('resize', () => { if (openMenu) openMenu.place(); });
    document.addEventListener('scroll', e => {
        if (openMenu && !(e.target.classList && e.target.classList.contains('lk-menu'))) openMenu.place();
    }, true);

    // ------------------------------------------------------------------
    // 2. Error ringkas + popup detail
    // ------------------------------------------------------------------
    const GENERIC = [
        'request cannot be processed because a request it depends on has failed',
        'the data services request could not be understood',
        'an exception was raised'
    ];
    const isGeneric = m => GENERIC.some(g => m.toLowerCase().includes(g));

    function decodeJSONString(s) {
        try { return JSON.parse('"' + s + '"'); } catch (e) { return s; }
    }

    // Ringkasan error: ambil "message" dari JSON SAP yang tertanam, buang detail generik & duplikat.
    function friendlyError(text) {
        const t = String(text || '').trim();
        if (!/[{\[]\s*"/.test(t) && t.length <= 220) return t;
        const msgs = [];
        const re = /"(?:message|value)"\s*:\s*"((?:[^"\\]|\\.)*)"/g;
        let m;
        while ((m = re.exec(t))) {
            const v = decodeJSONString(m[1]).trim();
            if (v && v.length > 3 && !isGeneric(v) && !msgs.includes(v)) msgs.push(v);
        }
        if (!msgs.length) {
            // Pesan yang sudah terpotong (JSON tidak utuh): ambil sisa teks setelah "message":"
            const cut = t.match(/"(?:message|value)"\s*:\s*"([^"]{4,})$/);
            if (cut) msgs.push(cut[1].replace(/\.{2,}$|…$/, '').trim() + '…');
        }
        const dependent = (t.match(/HTTP 424/g) || []).length;
        let prefix = t.split(/[{\[]/)[0].replace(/[:\s(]+$/, '').trim();
        if (prefix.length > 120) prefix = prefix.slice(0, 120) + '…';
        if (!msgs.length) return t.length > 220 ? t.slice(0, 220) + '…' : t;
        let out = (prefix ? prefix + ': ' : '') + msgs.slice(0, 4).join('; ');
        if (msgs.length > 4) out += ` (+${msgs.length - 4} pesan lain)`;
        if (dependent) out = out.replace(/[.\s]+$/, '') + `. ${dependent} item lain tidak diproses karena bergantung pada item yang gagal.`;
        return out;
    }
    window.uxFriendlyError = friendlyError;

    function prettyRaw(text) {
        const t = String(text || '');
        const a = t.indexOf('{'), b = t.lastIndexOf('}');
        if (a >= 0 && b > a) {
            try { return t.slice(0, a) + JSON.stringify(JSON.parse(t.slice(a, b + 1)), null, 2) + t.slice(b + 1); } catch (e) { /* bukan JSON utuh */ }
        }
        return t.replace(/\]; \[/g, '];\n[');
    }

    let errModal = null;
    function showErrorDetail(full) {
        if (typeof bootstrap === 'undefined') { alert(full); return; }
        if (!errModal) {
            const div = document.createElement('div');
            div.className = 'modal fade';
            div.id = 'uxErrModal';
            div.tabIndex = -1;
            div.innerHTML = `
                <div class="modal-dialog modal-lg modal-dialog-centered modal-dialog-scrollable">
                    <div class="modal-content border-0 shadow-lg rounded-4">
                        <div class="modal-header py-2 px-3 bg-danger-subtle">
                            <h6 class="modal-title fw-bold text-danger-emphasis"><i class="bi bi-exclamation-octagon me-2"></i>Detail error</h6>
                            <button type="button" class="btn-close" data-bs-dismiss="modal" aria-label="Tutup"></button>
                        </div>
                        <div class="modal-body p-3">
                            <div class="fw-semibold mb-1">Ringkasan</div>
                            <div class="ux-err-sum mb-3"></div>
                            <div class="d-flex justify-content-between align-items-center mb-1">
                                <span class="fw-semibold">Detail teknis</span>
                                <button type="button" class="btn btn-outline-secondary btn-sm py-0 ux-err-copy"><i class="bi bi-clipboard me-1"></i>Salin</button>
                            </div>
                            <pre class="ux-err-raw mb-0"></pre>
                        </div>
                    </div>
                </div>`;
            document.body.appendChild(div);
            div.querySelector('.ux-err-copy').addEventListener('click', e => {
                const raw = div.querySelector('.ux-err-raw').textContent;
                (navigator.clipboard ? navigator.clipboard.writeText(raw) : Promise.reject()).then(
                    () => { e.target.closest('button').innerHTML = '<i class="bi bi-check2 me-1"></i>Tersalin'; },
                    () => { }
                );
            });
            errModal = div;
        }
        errModal.querySelector('.ux-err-sum').textContent = friendlyError(full);
        errModal.querySelector('.ux-err-raw').textContent = prettyRaw(full);
        errModal.querySelector('.ux-err-copy').innerHTML = '<i class="bi bi-clipboard me-1"></i>Salin';
        bootstrap.Modal.getOrCreateInstance(errModal).show();
    }
    window.uxShowErrorDetail = showErrorDetail;

    const ERR_SELECTOR = '.err-text, .text-danger, .alert-danger, .invalid-feedback, .toast.bg-danger .toast-body, [data-ux-error]';
    const ERR_MIN = 160;
    function processError(el) {
        if (el.closest('#uxErrModal, .lk-menu, #lkModal, .sidebar')) return;
        if (el._uxRendered !== undefined && el.textContent === el._uxRendered) return;
        // Hanya elemen teks; jangan ubah elemen yang berisi kontrol / daftar / tabel.
        if (el.querySelector('ul, ol, table, button, input, select, textarea, form, .ux-err-summary')) return;
        if (el.querySelector('a') && !el.querySelector('.ux-err-more')) return;
        // Pesan lengkap bisa disimpan di data-ux-full / title bila teks yang tampil sudah dipotong halaman.
        const shown = el.textContent.trim();
        const alt = el.getAttribute('data-ux-full') || el.getAttribute('title') || '';
        const full = alt.trim().length > shown.length ? alt.trim() : shown;
        if (alt) el.removeAttribute('title');
        if (full.length < ERR_MIN && !/[{\[]\s*"/.test(full)) return;
        const summary = friendlyError(full);
        el.classList.add('ux-err');
        el.innerHTML = `<span class="ux-err-summary">${esc(summary)}</span><a role="button" tabindex="0" class="ux-err-more">Lihat detail</a>`;
        el._uxFull = full;
        el._uxRendered = el.textContent;
    }
    document.addEventListener('click', e => {
        const a = e.target.closest('.ux-err-more');
        if (!a) return;
        e.preventDefault();
        e.stopPropagation();
        const host = a.closest('.ux-err');
        if (host) showErrorDetail(host._uxFull || host.textContent);
    }, true);
    document.addEventListener('keydown', e => {
        if ((e.key === 'Enter' || e.key === ' ') && e.target.classList && e.target.classList.contains('ux-err-more')) { e.preventDefault(); e.target.click(); }
    });

    // ------------------------------------------------------------------
    // 3. Layout responsif
    // ------------------------------------------------------------------
    function setupSidebar() {
        const toggle = document.querySelector('.ux-menu-toggle');
        const backdrop = document.querySelector('.ux-backdrop');
        if (!toggle) return;
        const close = () => document.body.classList.remove('ux-sidebar-open');
        toggle.addEventListener('click', () => document.body.classList.toggle('ux-sidebar-open'));
        if (backdrop) backdrop.addEventListener('click', close);
        document.querySelectorAll('.sidebar a.nav-link[href]').forEach(a => a.addEventListener('click', close));
        document.addEventListener('keydown', e => { if (e.key === 'Escape') close(); });
        window.addEventListener('resize', () => { if (window.innerWidth >= 992) close(); });
    }

    function wrapTable(t) {
        if (t._uxWrapped || t.closest('.table-responsive, .table-wrap, .lk-menu, .modal-body .table-responsive, .dataTables_wrapper')) return;
        const p = t.parentElement;
        if (!p || getComputedStyle(p).overflowX === 'auto' || getComputedStyle(p).overflowX === 'scroll') { t._uxWrapped = true; return; }
        const w = document.createElement('div');
        w.className = 'table-responsive';
        p.insertBefore(w, t);
        w.appendChild(t);
        t._uxWrapped = true;
    }

    // ------------------------------------------------------------------
    // Scroll di dalam tabel: tabel utama halaman mengisi sisa tinggi layar dan ber-scroll sendiri
    // (header kolom sticky), sehingga halaman tidak perlu di-scroll oleh browser.
    // ------------------------------------------------------------------
    const FIT_MIN = 280, FIT_MIN_WIDTH = 768;
    const FIT_SKIP = '.modal, .lk-menu, .stg-grid-wrap, [data-no-fit]';

    function scrollParentOf(el) {
        for (let p = el.parentElement; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
            const oy = getComputedStyle(p).overflowY;
            if (oy === 'auto' || oy === 'scroll') return p;
        }
        return null;
    }

    // Tinggi yang dipakai elemen setelah kartu (saudara berikutnya, margin & padding bawah) sampai akhir kolom konten.
    function spaceBelow(card, container) {
        const px = v => parseFloat(v) || 0;
        let sum = px(getComputedStyle(card).marginBottom);
        for (let el = card; el && el !== container && el !== document.body; el = el.parentElement) {
            for (let sib = el.nextElementSibling; sib; sib = sib.nextElementSibling) {
                const cs = getComputedStyle(sib);
                if (cs.display === 'none' || cs.position === 'fixed' || cs.position === 'absolute') continue;
                sum += sib.getBoundingClientRect().height + px(cs.marginTop) + px(cs.marginBottom);
            }
            const parent = el.parentElement;
            if (parent && parent !== document.body) {
                const ps = getComputedStyle(parent);
                sum += px(ps.paddingBottom) + px(ps.borderBottomWidth) + (parent === container ? 0 : px(ps.marginBottom));
            }
        }
        return sum;
    }

    // single=true: satu-satunya tabel yang tampil -> isi sisa layar (halaman tidak perlu scroll).
    // single=false: beberapa tabel tampil bersamaan -> tiap tabel maks. ±60% layar, halaman boleh scroll antarbagian.
    function fitOne(w, single) {
        if (!w.isConnected || w.offsetParent === null) return; // tab/collapse tersembunyi: dihitung saat tampil
        if (window.innerWidth < FIT_MIN_WIDTH) {
            if (w.classList.contains('ux-scroll')) { w.classList.remove('ux-scroll', 'ux-scrolled'); w.style.maxHeight = ''; }
            return;
        }
        const sp = scrollParentOf(w);
        const r = w.getBoundingClientRect();
        const spTop = sp ? sp.getBoundingClientRect().top : 0;
        const top = r.top - spTop + (sp ? sp.scrollTop : window.scrollY);
        const viewH = sp ? sp.clientHeight : window.innerHeight;
        const card = w.closest('.main-card, .card') || w;
        const cr = card.getBoundingClientRect();
        const after = Math.max(0, cr.bottom - r.bottom); // footer/pagination di bawah tabel
        const below = spaceBelow(card, sp);
        const fill = Math.floor(viewH - top - after - below) - 1;
        // Bila konten di bawah tabel banyak (mis. sandbox), sisa layar terlalu sempit:
        // pakai tinggi 60vh dan biarkan halaman bergulir ke section berikutnya.
        const h = single && fill >= FIT_MIN ? fill : Math.max(FIT_MIN, Math.round(viewH * 0.6));
        w.classList.add('ux-scroll');
        w.style.maxHeight = h + 'px';
        if (!w._uxScrollBound) {
            w._uxScrollBound = true;
            w.addEventListener('scroll', () => w.classList.toggle('ux-scrolled', w.scrollTop > 0), { passive: true });
        }
    }

    let fitQueued = false;
    function fitTables() {
        if (fitQueued) return;
        fitQueued = true;
        requestAnimationFrame(() => {
            fitQueued = false;
            const list = Array.from(document.querySelectorAll('.table-responsive, .table-wrap')).filter(w =>
                !w.closest(FIT_SKIP) && !w.parentElement.closest('.ux-scroll') && w.querySelector(':scope > table.table'));
            const visible = list.filter(w => w.offsetParent !== null);
            visible.forEach(w => fitOne(w, visible.length === 1));
        });
    }

    // ------------------------------------------------------------------
    // Inisialisasi & pemantauan DOM (konten dinamis dari fetch / modal)
    // ------------------------------------------------------------------
    function scan(root) {
        if (!root || !root.querySelectorAll) return;
        if (root.tagName === 'SELECT') enhance(root);
        root.querySelectorAll('select').forEach(enhance);
        root.querySelectorAll('table.table').forEach(wrapTable);
        if (root.querySelector && (root.matches('table, .table-responsive, .table-wrap') || root.querySelector('table'))) fitTables();
        if (root.matches && root.matches(ERR_SELECTOR)) processError(root);
        root.querySelectorAll(ERR_SELECTOR).forEach(processError);
    }

    let pending = new Set(), scheduled = false;
    function schedule(node) {
        pending.add(node);
        if (scheduled) return;
        scheduled = true;
        requestAnimationFrame(() => {
            scheduled = false;
            const nodes = Array.from(pending);
            pending = new Set();
            nodes.forEach(n => {
                if (!n.isConnected) return;
                scan(n);
                const host = n.closest && n.closest(ERR_SELECTOR);
                if (host) processError(host);
            });
        });
    }

    function init() {
        setupSidebar();
        scan(document.body);
        fitTables();
        window.addEventListener('resize', fitTables);
        window.addEventListener('load', fitTables);
        // Tab/collapse/alert yang muncul atau hilang menggeser posisi tabel.
        ['shown.bs.tab', 'shown.bs.collapse', 'hidden.bs.collapse', 'closed.bs.alert'].forEach(ev => document.addEventListener(ev, fitTables));
        if (window.ResizeObserver) new ResizeObserver(fitTables).observe(document.body);
        new MutationObserver(muts => {
            for (const m of muts) {
                if (m.type === 'characterData') {
                    if (m.target.parentElement) schedule(m.target.parentElement);
                    continue;
                }
                const t = m.target;
                if (t.closest && t.closest('.lk-menu, #lkModal .lk-modal-list')) continue;
                m.addedNodes.forEach(n => { if (n.nodeType === 1) schedule(n); else if (n.nodeType === 3 && n.parentElement) schedule(n.parentElement); });
            }
        }).observe(document.body, { childList: true, subtree: true, characterData: true });
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
    else init();
})();
