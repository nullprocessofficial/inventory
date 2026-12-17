/**
 * IT Inventory — app.js
 *
 * Responsibilities:
 *  1. htmx CSRF token injection
 *  2. Client-side photo compression (canvas → WebP, ≤1280px, ~75% quality)
 *     before upload, with before/after file size display
 *  3. Sidebar mobile toggle
 *  4. Track-mode toggle on new asset page
 *  5. TOTP input auto-submit on 6 digits
 */

'use strict';

// ── CSRF token: inject into every htmx request ───────────────────────────────
document.addEventListener('htmx:configRequest', (e) => {
  const meta = document.querySelector('meta[name="csrf-token"]');
  if (meta) {
    e.detail.headers['X-CSRF-Token'] = meta.content;
  }
});

// ── Sidebar mobile toggle ─────────────────────────────────────────────────────
const sidebar        = document.getElementById('sidebar');
const menuToggle     = document.getElementById('menuToggle');
const sidebarOverlay = document.getElementById('sidebarOverlay');

function openSidebar() {
  sidebar        && sidebar.classList.add('open');
  sidebarOverlay && sidebarOverlay.classList.add('visible');
  document.body.style.overflow = 'hidden';
}

function closeSidebar() {
  sidebar        && sidebar.classList.remove('open');
  sidebarOverlay && sidebarOverlay.classList.remove('visible');
  document.body.style.overflow = '';
}

menuToggle     && menuToggle.addEventListener('click', openSidebar);
sidebarOverlay && sidebarOverlay.addEventListener('click', closeSidebar);

// Close sidebar when a nav link is tapped on mobile
if (sidebar) {
  sidebar.querySelectorAll('.nav-item').forEach(link => {
    link.addEventListener('click', () => {
      if (window.innerWidth <= 900) closeSidebar();
    });
  });
}

// ── Photo compression + upload ────────────────────────────────────────────────
const MAX_EDGE    = 1280;
const WEBP_QUALITY = 0.75;
const UPLOAD_URL  = '/photos/upload';

/**
 * Compresses an image File to WebP using an offscreen canvas.
 * Falls back to the original file if WebP is not supported.
 * @param {File} file
 * @param {function(Blob, number)} callback  (compressedBlob, originalBytes)
 */
function compressToWebP(file, callback) {
  const originalSize = file.size;
  const img = new Image();
  const url  = URL.createObjectURL(file);

  img.onload = function () {
    URL.revokeObjectURL(url);

    let w = img.naturalWidth;
    let h = img.naturalHeight;

    if (w > MAX_EDGE || h > MAX_EDGE) {
      if (w > h) { h = Math.round(h * MAX_EDGE / w); w = MAX_EDGE; }
      else        { w = Math.round(w * MAX_EDGE / h); h = MAX_EDGE; }
    }

    const canvas = document.createElement('canvas');
    canvas.width  = w;
    canvas.height = h;
    const ctx = canvas.getContext('2d');
    ctx.drawImage(img, 0, 0, w, h);

    canvas.toBlob(
      (blob) => {
        if (!blob || blob.size >= originalSize) {
          // Compression unhelpful — send original
          callback(file, originalSize);
        } else {
          callback(blob, originalSize);
        }
      },
      'image/webp',
      WEBP_QUALITY
    );
  };

  img.onerror = function () {
    URL.revokeObjectURL(url);
    callback(file, originalSize); // fallback
  };

  img.src = url;
}

/**
 * Uploads a blob to /photos/upload and returns the JSON response.
 * @param {Blob} blob
 * @param {number} originalSize
 * @returns {Promise<{photo_id, original_size_bytes, compressed_size_bytes}>}
 */
async function uploadPhoto(blob, originalSize) {
  const form = new FormData();
  form.append('photo', blob, 'photo.webp');

  const csrfMeta = document.querySelector('meta[name="csrf-token"]');
  const headers  = {};
  if (csrfMeta) headers['X-CSRF-Token'] = csrfMeta.content;

  const resp = await fetch(UPLOAD_URL, { method: 'POST', headers, body: form });
  if (!resp.ok) {
    const err = await resp.json().catch(() => ({ error: 'Upload failed' }));
    throw new Error(err.error || 'Upload failed');
  }
  const data = await resp.json();
  data._original_size = originalSize; // carry through for display
  return data;
}

/**
 * Formats bytes to a human-readable string.
 */
function fmtBytes(n) {
  if (n < 1024)       return n + ' B';
  if (n < 1024*1024)  return (n / 1024).toFixed(1) + ' KB';
  return (n / (1024*1024)).toFixed(1) + ' MB';
}

/**
 * Wires up a .photo-upload-zone container (safe across modals and multiple forms).
 * @param {HTMLElement} zone
 */
function wirePhotoZone(zone) {
  if (!zone) return;
  const input = zone.querySelector('.photo-input');
  if (!input || input.dataset.wired === '1') return;
  input.dataset.wired = '1';

  const promptEl = zone.querySelector('.photo-upload-prompt');
  const gridEl   = zone.querySelector('.photo-preview-grid');
  const hidden   = zone.querySelector('input[type="hidden"]')
    || (zone.parentElement && zone.parentElement.querySelector('input[type="hidden"]'))
    || (input.dataset.target ? document.getElementById(input.dataset.target) : null);

  input.addEventListener('change', async function () {
    const files = Array.from(input.files || []);
    if (files.length === 0) return;

    // Single-photo slots (e.g. Before Photo) replace any prior selection on retake;
    // multi-photo slots (Check-In / Damage) append across batches.
    if (!input.multiple) {
      if (gridEl) gridEl.innerHTML = '';
      if (hidden) {
        hidden._photoIDs = [];
        hidden.value = '';
      }
    }

    if (gridEl) gridEl.style.display = 'flex';
    if (promptEl) promptEl.style.display = 'none';

    let photoIDs = [];
    if (hidden) {
      if (!hidden._photoIDs) {
        hidden._photoIDs = hidden.value ? hidden.value.split(',').filter(Boolean) : [];
      }
      photoIDs = hidden._photoIDs;
    }

    for (let i = 0; i < files.length; i++) {
      const file = files[i];
      const thumb = document.createElement('div');
      thumb.className = 'photo-thumb-card';
      thumb.style.cssText = 'position:relative; width:120px; border-radius:8px; overflow:hidden; background:rgba(255,255,255,0.05); padding:4px; font-size:11px;';

      const img = document.createElement('img');
      img.src = URL.createObjectURL(file);
      img.style.cssText = 'width:100%; height:90px; object-fit:cover; border-radius:6px; display:block;';

      const stats = document.createElement('div');
      stats.style.cssText = 'padding:4px 2px; color:var(--text-secondary); text-align:center;';
      stats.textContent = 'Compressing…';

      thumb.appendChild(img);
      thumb.appendChild(stats);
      if (gridEl) gridEl.appendChild(thumb);

      compressToWebP(file, async (blob, originalSize) => {
        try {
          const data = await uploadPhoto(blob, originalSize);
          photoIDs.push(String(data.photo_id));
          if (hidden) hidden.value = photoIDs.join(',');
          stats.textContent = '✓ ' + fmtBytes(data.compressed_size_bytes);
          stats.style.color = 'var(--accent-emerald)';
        } catch (err) {
          stats.textContent = '⚠ Failed';
          stats.style.color = 'var(--accent-red)';
        }
      });
    }
  });
}

function wireAllPhotoZones(root) {
  if (!root || !root.querySelectorAll) return;
  root.querySelectorAll('.photo-upload-zone').forEach(wirePhotoZone);
}

wireAllPhotoZones(document);

// ── Track mode toggle (new asset page) ───────────────────────────────────────
function setTrackMode(mode) {
  const serialForm = document.getElementById('serialized-form');
  const stockForm  = document.getElementById('stock-form');
  const btnSerial  = document.getElementById('btn-track-serial');
  const btnStock   = document.getElementById('btn-track-stock');

  if (!serialForm) return;

  if (mode === 'serial') {
    serialForm.classList.remove('hidden');
    stockForm.classList.add('hidden');
    btnSerial.classList.add('active');
    btnStock.classList.remove('active');
  } else {
    serialForm.classList.add('hidden');
    stockForm.classList.remove('hidden');
    btnStock.classList.add('active');
    btnSerial.classList.remove('active');
  }
}

// Activate serial mode by default
setTrackMode('serial');

// ── TOTP input: auto-submit on 6-digit entry ──────────────────────────────────
(function () {
  const totpInputs = document.querySelectorAll('.totp-input');
  totpInputs.forEach((input) => {
    input.addEventListener('input', function () {
      // Strip non-digits
      this.value = this.value.replace(/\D/g, '');
      if (this.value.length === 6) {
        const form = this.closest('form');
        if (form) form.submit();
      }
    });
  });
})();

// ── Flash message auto-dismiss ────────────────────────────────────────────────
(function () {
  const flash = document.getElementById('flash-message');
  if (flash) {
    setTimeout(() => {
      flash.style.transition = 'opacity 0.4s ease';
      flash.style.opacity = '0';
      setTimeout(() => flash.remove(), 400);
    }, 5000);
  }
})();

// ── Confirm dangerous actions ─────────────────────────────────────────────────
document.addEventListener('click', (e) => {
  const btn = e.target.closest('[data-confirm]');
  if (btn) {
    const msg = btn.dataset.confirm || 'Are you sure?';
    if (!confirm(msg)) e.preventDefault();
  }
});

// ── htmx smooth swap transition ──────────────────────────────────────────────
document.addEventListener('htmx:beforeSwap', (e) => {
  if (e.detail.target) {
    e.detail.target.style.opacity = '0.6';
    e.detail.target.style.transition = 'opacity 0.15s ease';
  }
});
document.addEventListener('htmx:afterSwap', (e) => {
  if (e.detail.target) {
    e.detail.target.style.opacity = '1';
    wireAllPhotoZones(e.detail.target);
  }
});

// ── upper filter (used in templates via pipe) ──────────────────────────────────
// Go templates don't have 'upper' built-in, so we handle it server-side.
// Nothing to do in JS for that.
