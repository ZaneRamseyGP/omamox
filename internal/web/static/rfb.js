/* Omamox Pure-JS RFB 3.8 VNC Client
 * Zero external dependencies. Supports Raw (0), CopyRect (1), and DesktopSize (-223)
 * over raw binary WebSocket to QEMU VNC, with full X11 keysyms & Hyprland helpers.
 */
(function (global) {
  'use strict';

  const ENC = new TextEncoder();
  const DEC = new TextDecoder();
  const view = (u8, off = 0, len = u8.byteLength - off) => new DataView(u8.buffer, u8.byteOffset + off, len);
  const mouseBit = (b) => (b === 0 ? 1 : b === 1 ? 2 : b === 2 ? 4 : 0);

  const KEYSYM_MAP = {
    Backspace: 0xff08,
    Tab: 0xff09,
    Enter: 0xff0d,
    Escape: 0xff1b,
    Insert: 0xff63,
    Delete: 0xffff,
    Home: 0xff50,
    End: 0xff57,
    PageUp: 0xff55,
    PageDown: 0xff56,
    ArrowLeft: 0xff51,
    ArrowUp: 0xff52,
    ArrowRight: 0xff53,
    ArrowDown: 0xff54,
    F1: 0xffbe,
    F2: 0xffbf,
    F3: 0xffc0,
    F4: 0xffc1,
    F5: 0xffc2,
    F6: 0xffc3,
    F7: 0xffc4,
    F8: 0xffc5,
    F9: 0xffc6,
    F10: 0xffc7,
    F11: 0xffc8,
    F12: 0xffc9,
    ShiftLeft: 0xffe1,
    ShiftRight: 0xffe2,
    ControlLeft: 0xffe3,
    ControlRight: 0xffe4,
    AltLeft: 0xffe9,
    AltRight: 0xffea,
    MetaLeft: 0xffeb,
    MetaRight: 0xffec,
    CapsLock: 0xffe5,
    PrintScreen: 0xff61,
    Pause: 0xff13
  };

  function domKeyToKeysym(e) {
    if (KEYSYM_MAP[e.code]) return KEYSYM_MAP[e.code];
    if (KEYSYM_MAP[e.key]) return KEYSYM_MAP[e.key];
    if (e.key === 'Shift') return 0xffe1;
    if (e.key === 'Control') return 0xffe3;
    if (e.key === 'Alt') return 0xffe9;
    if (e.key === 'Meta' || e.key === 'OS') return 0xffeb;
    if (e.key && e.key.length === 1) {
      const cp = e.key.codePointAt(0);
      if (cp >= 0x20 && cp <= 0xff) return cp;
      if (cp > 0xff) return 0x01000000 | cp;
    }
    return 0;
  }

  class ByteQueue {
    constructor() {
      this.chunks = [];
      this.offset = 0;
      this.length = 0;
    }

    push(u8) {
      if (!u8 || u8.byteLength === 0) return;
      this.chunks.push(u8);
      this.length += u8.byteLength;
    }

    peek(n) {
      if (n <= 0) return new Uint8Array(0);
      if (this.length < n) return null;
      if (this.chunks[0].byteLength - this.offset >= n) {
        return this.chunks[0].subarray(this.offset, this.offset + n);
      }
      const out = new Uint8Array(n);
      let pos = 0;
      let idx = 0;
      let off = this.offset;
      while (pos < n) {
        const c = this.chunks[idx];
        const take = Math.min(n - pos, c.byteLength - off);
        out.set(c.subarray(off, off + take), pos);
        pos += take;
        idx++;
        off = 0;
      }
      return out;
    }

    read(n) {
      if (n <= 0) return new Uint8Array(0);
      const data = this.peek(n);
      if (!data) return null;
      this.skip(n);
      return data;
    }

    skip(n) {
      if (n <= 0) return;
      let rem = n;
      this.length -= n;
      while (rem > 0 && this.chunks.length > 0) {
        const avail = this.chunks[0].byteLength - this.offset;
        if (rem >= avail) {
          rem -= avail;
          this.chunks.shift();
          this.offset = 0;
        } else {
          this.offset += rem;
          rem = 0;
        }
      }
    }
  }

  class OmamoxRFB {
    constructor(canvas, opts = {}) {
      this.canvas = canvas;
      this.ctx = canvas.getContext('2d', { alpha: false });
      this.onState = opts.onState || (() => {});
      this.onResize = opts.onResize || (() => {});
      this.onClipboard = opts.onClipboard || (() => {});

      this.ws = null;
      this.state = 'disconnected';
      this.queue = new ByteQueue();
      this.fbWidth = 0;
      this.fbHeight = 0;
      this.desktopName = '';
      this.buttonMask = 0;
      this._pressedKeys = new Map();
      this._lastPointerX = 0;
      this._lastPointerY = 0;
      this._pendingRects = 0;
      this._currentRect = null;
      this._inUpdate = false;
      this._needFullUpdate = false;
      this._reqTimer = null;

      this.canvas.tabIndex = 0;
      this._bindInput();
    }

    connect(wsUrl) {
      this.disconnect();
      this.queue = new ByteQueue();
      this._pendingRects = 0;
      this._currentRect = null;
      this._inUpdate = false;
      this._needFullUpdate = false;
      this._setState('connecting', 'Connecting to VNC...');

      const ws = new WebSocket(wsUrl);
      ws.binaryType = 'arraybuffer';
      this.ws = ws;

      ws.onopen = () => {
        this.rfbPhase = 'version';
        this._setState('handshaking', 'RFB handshake...');
      };

      ws.onmessage = (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          this.queue.push(new Uint8Array(ev.data));
          this._process();
        }
      };

      ws.onerror = () => {
        this._setState('error', 'VNC socket error');
      };

      ws.onclose = (ev) => {
        if (this.ws === ws) {
          this.ws = null;
          clearTimeout(this._reqTimer);
          this._pressedKeys.clear();
          this.buttonMask = 0;
          if (this.state !== 'error') {
            const msg = ev.reason || (this.state === 'connected' ? 'VNC disconnected' : 'Could not connect to VNC');
            this._setState('disconnected', msg);
          }
        }
      };
    }

    disconnect(keepError = false) {
      clearTimeout(this._reqTimer);
      this._releaseAllInput();
      if (this.ws) {
        const ws = this.ws;
        this.ws = null;
        try { ws.close(); } catch (_) {}
      }
      if (!keepError) {
        this._setState('disconnected', 'Disconnected');
      }
    }

    _releaseAllInput() {
      if (this.rfbPhase === 'normal' && this.ws && this.ws.readyState === WebSocket.OPEN) {
        for (const ks of this._pressedKeys.values()) {
          this.sendKey(ks, false);
        }
        if (this.buttonMask !== 0) {
          this._sendPointer(this._lastPointerX, this._lastPointerY, 0);
        }
      }
      this._pressedKeys.clear();
      this.buttonMask = 0;
    }

    _setState(state, message) {
      this.state = state;
      this.onState(state, message);
    }

    _fail(message) {
      this._setState('error', message);
      this.disconnect(true);
    }

    _send(u8) {
      if (this.ws && this.ws.readyState === WebSocket.OPEN) {
        this.ws.send(u8);
      }
    }

    _process() {
      while (true) {
        if (this.rfbPhase === 'version') {
          const buf = this.queue.read(12);
          if (!buf) return;
          const verStr = DEC.decode(buf);
          const legacy = verStr.startsWith('RFB 003.003');
          this._send(ENC.encode(legacy ? 'RFB 003.003\n' : 'RFB 003.008\n'));
          this.rfbPhase = legacy ? 'sec33' : 'secTypes';
          continue;
        }

        if (this.rfbPhase === 'sec33') {
          const buf = this.queue.read(4);
          if (!buf) return;
          const secType = view(buf).getUint32(0, false);
          if (secType !== 1) return this._fail(`Unsupported VNC auth type (${secType})`);
          this._send(new Uint8Array([1])); // ClientInit shared=1
          this.rfbPhase = 'serverInit';
          continue;
        }

        if (this.rfbPhase === 'secTypes') {
          const head = this.queue.peek(1);
          if (!head) return;
          const count = head[0];
          if (count === 0) {
            if (this.queue.length < 5) return;
            const reasonLen = view(this.queue.peek(5), 1, 4).getUint32(0, false);
            if (this.queue.length < 5 + reasonLen) return;
            const full = this.queue.read(5 + reasonLen);
            return this._fail(DEC.decode(full.subarray(5)) || 'VNC connection refused');
          }
          if (this.queue.length < 1 + count) return;
          const buf = this.queue.read(1 + count);
          if (!buf.subarray(1).includes(1)) {
            return this._fail('VNC server requires authentication not supported by browser client');
          }
          this._send(new Uint8Array([1])); // Select None (1)
          this.rfbPhase = 'secResult';
          continue;
        }

        if (this.rfbPhase === 'secResult') {
          const buf = this.queue.read(4);
          if (!buf) return;
          if (view(buf).getUint32(0, false) !== 0) return this._fail('VNC security handshake failed');
          this._send(new Uint8Array([1])); // ClientInit shared=1
          this.rfbPhase = 'serverInit';
          continue;
        }

        if (this.rfbPhase === 'serverInit') {
          if (this.queue.length < 24) return;
          const nameLen = view(this.queue.peek(24)).getUint32(20, false);
          if (this.queue.length < 24 + nameLen) return;
          const full = this.queue.read(24 + nameLen);
          const fdv = view(full, 0, 24);
          this.fbWidth = fdv.getUint16(0, false);
          this.fbHeight = fdv.getUint16(2, false);
          this.desktopName = DEC.decode(full.subarray(24));

          this._resizeCanvas(this.fbWidth, this.fbHeight);
          this._sendSetPixelFormat();
          this._sendSetEncodings();
          this._requestFramebufferUpdate(false);

          this.rfbPhase = 'normal';
          this._setState('connected', `${this.desktopName || 'VNC'} (${this.fbWidth}×${this.fbHeight})`);
          continue;
        }

        if (this.rfbPhase === 'normal') {
          if (!this._processNormal()) return;
        } else {
          return;
        }
      }
    }

    _resizeCanvas(w, h) {
      this.fbWidth = Math.max(1, w);
      this.fbHeight = Math.max(1, h);
      this.canvas.width = this.fbWidth;
      this.canvas.height = this.fbHeight;
      this.onResize(this.fbWidth, this.fbHeight);
    }

    _sendSetPixelFormat() {
      // Request 32-bit little-endian RGBX (R at byte 0, G at byte 1, B at byte 2) -> direct ImageData copy!
      const msg = new Uint8Array(20);
      const dv = new DataView(msg.buffer);
      msg[0] = 0; // SetPixelFormat
      msg[4] = 32; // bits-per-pixel
      msg[5] = 24; // depth
      msg[6] = 0; // big-endian = false
      msg[7] = 1; // true-colour = true
      dv.setUint16(8, 255, false);  // red-max
      dv.setUint16(10, 255, false); // green-max
      dv.setUint16(12, 255, false); // blue-max
      msg[14] = 0;  // red-shift
      msg[15] = 8;  // green-shift
      msg[16] = 16; // blue-shift
      this._send(msg);
    }

    _sendSetEncodings() {
      // CopyRect (1), Raw (0), DesktopSize (-223)
      const encs = [1, 0, -223];
      const msg = new Uint8Array(4 + encs.length * 4);
      const dv = new DataView(msg.buffer);
      msg[0] = 2; // SetEncodings
      dv.setUint16(2, encs.length, false);
      for (let i = 0; i < encs.length; i++) {
        dv.setInt32(4 + i * 4, encs[i], false);
      }
      this._send(msg);
    }

    _requestFramebufferUpdate(incremental) {
      const msg = new Uint8Array(10);
      const dv = new DataView(msg.buffer);
      msg[0] = 3; // FramebufferUpdateRequest
      msg[1] = incremental ? 1 : 0;
      dv.setUint16(2, 0, false);
      dv.setUint16(4, 0, false);
      dv.setUint16(6, this.fbWidth, false);
      dv.setUint16(8, this.fbHeight, false);
      this._send(msg);
    }

    _processNormal() {
      if (this._inUpdate) {
        return this._processUpdateRects();
      }

      const head = this.queue.peek(1);
      if (!head) return false;
      const msgType = head[0];

      if (msgType === 0) {
        if (this.queue.length < 4) return false;
        this._pendingRects = view(this.queue.read(4)).getUint16(2, false);
        this._currentRect = null;
        this._inUpdate = true;
        return this._processUpdateRects();
      }

      if (msgType === 1) {
        if (this.queue.length < 6) return false;
        const total = 6 + view(this.queue.peek(6)).getUint16(4, false) * 6;
        if (this.queue.length < total) return false;
        this.queue.skip(total);
        return true;
      }

      if (msgType === 2) {
        this.queue.skip(1);
        return true;
      }

      if (msgType === 3) {
        if (this.queue.length < 8) return false;
        const len = view(this.queue.peek(8)).getUint32(4, false);
        if (this.queue.length < 8 + len) return false;
        this.onClipboard(DEC.decode(this.queue.read(8 + len).subarray(8)));
        return true;
      }

      this._fail(`Unexpected RFB message type ${msgType}`);
      return false;
    }

    _processUpdateRects() {
      while (this._pendingRects > 0 || this._currentRect) {
        if (!this._currentRect) {
          if (this.queue.length < 12) return false;
          const dv = view(this.queue.read(12));
          this._currentRect = {
            x: dv.getUint16(0, false),
            y: dv.getUint16(2, false),
            w: dv.getUint16(4, false),
            h: dv.getUint16(6, false),
            enc: dv.getInt32(8, false)
          };
          this._pendingRects--;
        }

        const r = this._currentRect;
        if (r.enc === -223) {
          this._resizeCanvas(r.w, r.h);
          this._needFullUpdate = true;
          this._currentRect = null;
          continue;
        }

        if (r.enc === 1) {
          if (this.queue.length < 4) return false;
          const dv = view(this.queue.read(4));
          if (r.w > 0 && r.h > 0) {
            this.ctx.drawImage(this.canvas, dv.getUint16(0, false), dv.getUint16(2, false), r.w, r.h, r.x, r.y, r.w, r.h);
          }
          this._currentRect = null;
          continue;
        }

        if (r.enc === 0) {
          if (r.w === 0 || r.h === 0) {
            this._currentRect = null;
            continue;
          }
          const byteLen = r.w * r.h * 4;
          if (this.queue.length < byteLen) return false;
          const pixels = this.queue.read(byteLen);
          const img = this.ctx.createImageData(r.w, r.h);
          const dst = img.data;
          dst.set(pixels);
          for (let i = 3; i < dst.length; i += 4) dst[i] = 255;
          this.ctx.putImageData(img, r.x, r.y);
          this._currentRect = null;
          continue;
        }

        this._fail(`Unsupported RFB encoding ${r.enc}`);
        return false;
      }

      this._inUpdate = false;
      // Request next framebuffer update cleanly (full non-incremental if DesktopSize just cleared canvas)
      const incremental = !this._needFullUpdate;
      this._needFullUpdate = false;
      clearTimeout(this._reqTimer);
      this._reqTimer = setTimeout(() => {
        if (this.ws && this.ws.readyState === WebSocket.OPEN && this.rfbPhase === 'normal') {
          this._requestFramebufferUpdate(incremental);
        }
      }, incremental ? 16 : 0);
      return true;
    }

    // ---- Pointer & Keyboard ----
    sendKey(keysym, down) {
      if (!keysym || this.rfbPhase !== 'normal') return;
      const msg = new Uint8Array(8);
      const dv = new DataView(msg.buffer);
      msg[0] = 4; // KeyEvent
      msg[1] = down ? 1 : 0;
      dv.setUint32(4, keysym >>> 0, false);
      this._send(msg);
    }

    sendCombo(keysyms) {
      if (!Array.isArray(keysyms) || keysyms.length === 0) return;
      for (const k of keysyms) this.sendKey(k, true);
      setTimeout(() => {
        for (let i = keysyms.length - 1; i >= 0; i--) this.sendKey(keysyms[i], false);
      }, 45);
    }

    _sendPointer(x, y, mask) {
      if (this.rfbPhase !== 'normal') return;
      const cx = Math.max(0, Math.min(this.fbWidth - 1, Math.round(x)));
      const cy = Math.max(0, Math.min(this.fbHeight - 1, Math.round(y)));
      this._lastPointerX = cx;
      this._lastPointerY = cy;
      const msg = new Uint8Array(6);
      const dv = new DataView(msg.buffer);
      msg[0] = 5; // PointerEvent
      msg[1] = mask & 0xff;
      dv.setUint16(2, cx, false);
      dv.setUint16(4, cy, false);
      this._send(msg);
    }

    _coordsFromEvent(e) {
      const rect = this.canvas.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 };
      const scaleX = this.fbWidth / rect.width;
      const scaleY = this.fbHeight / rect.height;
      return {
        x: (e.clientX - rect.left) * scaleX,
        y: (e.clientY - rect.top) * scaleY
      };
    }

    _listen(target, ev, fn, opts) {
      target.addEventListener(ev, fn, opts);
      this._unbinds.push(() => target.removeEventListener(ev, fn, opts));
    }

    _bindInput() {
      this._unbinds = [];
      const onMove = (e) => {
        if (this.rfbPhase !== 'normal') return;
        const p = this._coordsFromEvent(e);
        this._sendPointer(p.x, p.y, this.buttonMask);
      };
      const onDown = (e) => {
        if (this.rfbPhase !== 'normal') return;
        e.preventDefault();
        this.canvas.focus();
        this.buttonMask |= mouseBit(e.button);
        const p = this._coordsFromEvent(e);
        this._sendPointer(p.x, p.y, this.buttonMask);
      };
      const onUp = (e) => {
        if (this.rfbPhase !== 'normal' || this.buttonMask === 0) return;
        const bit = mouseBit(e.button);
        if ((this.buttonMask & bit) === 0) return;
        e.preventDefault();
        this.buttonMask &= ~bit;
        const p = this._coordsFromEvent(e);
        this._sendPointer(p.x, p.y, this.buttonMask);
      };
      const onWheel = (e) => {
        if (this.rfbPhase !== 'normal') return;
        e.preventDefault();
        const bit = e.deltaY < 0 ? 8 : 16;
        const p = this._coordsFromEvent(e);
        this._sendPointer(p.x, p.y, this.buttonMask | bit);
        this._sendPointer(p.x, p.y, this.buttonMask);
      };
      const onKeyDown = (e) => {
        if (this.rfbPhase !== 'normal') return;
        const ks = domKeyToKeysym(e);
        if (!ks) return;
        e.preventDefault();
        e.stopPropagation();
        this._pressedKeys.set(e.code || e.key, ks);
        this.sendKey(ks, true);
      };
      const onKeyUp = (e) => {
        if (this.rfbPhase !== 'normal') return;
        const keyId = e.code || e.key;
        const ks = this._pressedKeys.has(keyId) ? this._pressedKeys.get(keyId) : domKeyToKeysym(e);
        this._pressedKeys.delete(keyId);
        if (!ks) return;
        e.preventDefault();
        e.stopPropagation();
        this.sendKey(ks, false);
      };
      const onBlur = () => this._releaseAllInput();

      this._listen(this.canvas, 'mousemove', onMove);
      this._listen(this.canvas, 'mousedown', onDown);
      this._listen(window, 'mouseup', onUp);
      this._listen(this.canvas, 'wheel', onWheel, { passive: false });
      this._listen(this.canvas, 'contextmenu', (e) => e.preventDefault());
      this._listen(this.canvas, 'keydown', onKeyDown);
      this._listen(this.canvas, 'keyup', onKeyUp);
      this._listen(this.canvas, 'blur', onBlur);
      this._listen(window, 'blur', onBlur);
    }

    destroy() {
      this.disconnect();
      for (const unbind of this._unbinds) unbind();
      this._unbinds = [];
    }
  }

  OmamoxRFB.ByteQueue = ByteQueue;
  global.OmamoxRFB = OmamoxRFB;
})(window);
