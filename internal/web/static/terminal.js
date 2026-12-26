/* Omamox Pure-JS High-DPI Canvas Terminal Emulator
 * Supports VT100 / xterm-256color / 24-bit TrueColor, alternate screen buffer,
 * scroll regions, DEC line drawing, SGR mouse reporting, bracketed paste,
 * copy/paste, scrollback, and ResizeObserver auto-fit. Zero external deps.
 */
(function (global) {
  'use strict';

  const FLAG_BOLD = 1;
  const FLAG_DIM = 2;
  const FLAG_ITALIC = 4;
  const FLAG_UNDERLINE = 8;
  const FLAG_INVERSE = 16;
  const FLAG_HIDDEN = 32;
  const FLAG_STRIKE = 64;
  const FLAG_WIDE_CONT = 128;

  const UTF8_DECODER = new TextDecoder('utf-8');
  const SGR_ON = { 1: FLAG_BOLD, 2: FLAG_DIM, 3: FLAG_ITALIC, 4: FLAG_UNDERLINE, 7: FLAG_INVERSE, 8: FLAG_HIDDEN, 9: FLAG_STRIKE };
  const SGR_OFF = { 22: FLAG_BOLD | FLAG_DIM, 23: FLAG_ITALIC, 24: FLAG_UNDERLINE, 27: FLAG_INVERSE, 28: FLAG_HIDDEN, 29: FLAG_STRIKE };
  const CURSOR_KEYS = { ArrowUp: 'A', ArrowDown: 'B', ArrowRight: 'C', ArrowLeft: 'D', Home: 'H', End: 'F' };
  const SS3_FKEYS = { F1: 'P', F2: 'Q', F3: 'R', F4: 'S' };
  const TILDE_KEYS = { Insert: 2, Delete: 3, PageUp: 5, PageDown: 6, F5: 15, F6: 17, F7: 18, F8: 19, F9: 20, F10: 21, F11: 23, F12: 24 };

  const THEME = {
    bg: '#0b0d14',
    fg: '#c0caf5',
    cursor: '#7aa2f7',
    cursorText: '#0b0d14',
    selection: 'rgba(122, 162, 247, 0.30)',
    scrollbar: 'rgba(122, 162, 247, 0.28)',
    ansi: [
      '#15161e', // 0 black
      '#f7768e', // 1 red
      '#9ece6a', // 2 green
      '#e0af68', // 3 yellow
      '#7aa2f7', // 4 blue
      '#bb9af7', // 5 magenta
      '#7dcfff', // 6 cyan
      '#a9b1d6', // 7 white
      '#414868', // 8 bright black
      '#ff899d', // 9 bright red
      '#9fe044', // 10 bright green
      '#faba4a', // 11 bright yellow
      '#8db0ff', // 12 bright blue
      '#c7a9ff', // 13 bright magenta
      '#a4daff', // 14 bright cyan
      '#c0caf5'  // 15 bright white
    ]
  };

  // Precompute 256-color palette
  const PALETTE_256 = new Array(256);
  for (let i = 0; i < 16; i++) PALETTE_256[i] = THEME.ansi[i];
  const cubeLevels = [0, 95, 135, 175, 215, 255];
  for (let i = 16; i < 232; i++) {
    const idx = i - 16;
    const r = cubeLevels[Math.floor(idx / 36)];
    const g = cubeLevels[Math.floor((idx % 36) / 6)];
    const b = cubeLevels[idx % 6];
    PALETTE_256[i] = rgbHex(r, g, b);
  }
  for (let i = 232; i < 256; i++) {
    const v = 8 + (i - 232) * 10;
    PALETTE_256[i] = rgbHex(v, v, v);
  }

  function rgbHex(r, g, b) {
    const clamp = (n) => Math.max(0, Math.min(255, n | 0));
    return (
      '#' +
      clamp(r).toString(16).padStart(2, '0') +
      clamp(g).toString(16).padStart(2, '0') +
      clamp(b).toString(16).padStart(2, '0')
    );
  }

  const DEC_GRAPHICS = {
    '`': '◆', a: '▒', b: '␉', c: '␌', d: '␍', e: '␊', f: '°', g: '±',
    h: '␤', i: '␋', j: '┘', k: '┐', l: '┌', m: '└', n: '┼', o: '⎺',
    p: '⎻', q: '─', r: '⎼', s: '⎽', t: '├', u: '┤', v: '┴', w: '┬',
    x: '│', y: '≤', z: '≥', '{': 'π', '|': '≠', '}': '£', '~': '·'
  };

  function isZeroWidthCodePoint(cp) {
    return (
      cp === 0x200b || // ZERO WIDTH SPACE
      cp === 0x200c || // ZERO WIDTH NON-JOINER
      cp === 0x200d || // ZERO WIDTH JOINER
      cp === 0x2060 || // WORD JOINER
      cp === 0xfeff || // ZERO WIDTH NO-BREAK SPACE
      (cp >= 0x0300 && cp <= 0x036f) || // Combining Diacritical Marks
      (cp >= 0x1ab0 && cp <= 0x1aff) || // Combining Diacritical Marks Extended
      (cp >= 0x1dc0 && cp <= 0x1dff) || // Combining Diacritical Marks Supplement
      (cp >= 0x20d0 && cp <= 0x20ff) || // Combining Diacritical Marks for Symbols
      (cp >= 0xfe00 && cp <= 0xfe0f) || // Variation Selectors
      (cp >= 0xfe20 && cp <= 0xfe2f) || // Combining Half Marks
      (cp >= 0xe0100 && cp <= 0xe01ef)  // Variation Selectors Supplement
    );
  }

  function isWideCodePoint(cp) {
    if (cp < 0x1100) return false;
    return (
      (cp >= 0x1100 && cp <= 0x115f) ||
      cp === 0x2329 || cp === 0x232a ||
      (cp >= 0x2e80 && cp <= 0x303e) ||
      (cp >= 0x3040 && cp <= 0xa4cf) ||
      (cp >= 0xac00 && cp <= 0xd7a3) ||
      (cp >= 0xf900 && cp <= 0xfaff) ||
      (cp >= 0xfe10 && cp <= 0xfe19) ||
      (cp >= 0xfe30 && cp <= 0xfe6f) ||
      (cp >= 0xff00 && cp <= 0xff60) ||
      (cp >= 0xffe0 && cp <= 0xffe6) ||
      (cp >= 0x1f300 && cp <= 0x1faff) ||
      (cp >= 0x20000 && cp <= 0x2fffd)
    );
  }

  function charWidth(cp) {
    if (isZeroWidthCodePoint(cp)) return 0;
    return isWideCodePoint(cp) ? 2 : 1;
  }

  function makeRow(cols) {
    return {
      chars: new Array(cols).fill(' '),
      fg: new Array(cols).fill(null),
      bg: new Array(cols).fill(null),
      flags: new Uint16Array(cols),
      wrapped: false
    };
  }

  function copyCell(dst, dCol, src, sCol) {
    dst.chars[dCol] = src.chars[sCol];
    dst.fg[dCol] = src.fg[sCol];
    dst.bg[dCol] = src.bg[sCol];
    dst.flags[dCol] = src.flags[sCol];
  }

  function resizeRow(row, newCols) {
    const oldCols = row.chars.length;
    if (oldCols === newCols) return row;
    const next = makeRow(newCols);
    next.wrapped = row.wrapped;
    const n = Math.min(oldCols, newCols);
    for (let i = 0; i < n; i++) copyCell(next, i, row, i);
    return next;
  }

  const STATE_GROUND = 0;
  const STATE_ESC = 1;
  const STATE_ESC_INTER = 2;
  const STATE_CSI = 3;
  const STATE_CSI_INTER = 4;
  const STATE_OSC = 5;
  const STATE_DCS = 6;

  class OmamoxTerminal {
    constructor(container, opts = {}) {
      this.container = container;
      this.fontSize = opts.fontSize || 13.5;
      this.fontFamily =
        opts.fontFamily ||
        '"JetBrainsMono Nerd Font", "JetBrains Mono", "CaskaydiaMono Nerd Font", "Fira Code", "DejaVu Sans Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace';
      this.scrollbackLimit = opts.scrollback || 5000;
      this.onData = opts.onData || (() => {});
      this.onResize = opts.onResize || (() => {});
      this.onTitle = opts.onTitle || (() => {});
      this.onCopy = opts.onCopy || (() => {});
      this.onBell = opts.onBell || (() => {});
      this.onModifierChange = opts.onModifierChange || (() => {});
      this.allowOsc52 = !!opts.allowOsc52;

      this.cols = opts.cols || 100;
      this.rows = opts.rows || 30;
      this.charW = 8;
      this.lineH = 18;
      this.dpr = window.devicePixelRatio || 1;
      this.ctrlModifier = false;

      this.decoder = new TextDecoder('utf-8');
      this._initDom();
      this._measureFont();
      this._resetState();

      this._dirty = true;
      this._rafId = null;
      this._vvRafId = null;
      this._blinkOn = true;
      this._focused = false;
      this._selecting = false;
      this._selection = null; // {startRow, startCol, endRow, endCol} in absolute coordinates
      this._mousePressedBtn = -1;
      this._lastClickTime = 0;
      this._clickCount = 0;
      this._composing = false;
      this._skipNextInput = false;
      this._lastTouchTime = 0;
      this._touchState = null;

      this._blinkTimer = setInterval(() => {
        if (this.cursorBlink && this.cursorVisible && this._focused) {
          this._blinkOn = !this._blinkOn;
          this._scheduleRender();
        }
      }, 560);

      this._bindEvents();
      this.fit();
      this._scheduleRender();
    }

    _initDom() {
      this.container.innerHTML = '';
      this.container.style.position = 'relative';
      this.container.style.overflow = 'hidden';
      this.container.style.background = THEME.bg;
      this.container.style.cursor = 'text';

      this.canvas = document.createElement('canvas');
      this.canvas.style.display = 'block';
      this.canvas.style.width = '100%';
      this.canvas.style.height = '100%';
      this.canvas.style.touchAction = 'none';
      this.container.appendChild(this.canvas);
      this.ctx = this.canvas.getContext('2d', { alpha: false });

      this.inputEl = document.createElement('textarea');
      this.inputEl.className = 'term-input-proxy';
      this.inputEl.setAttribute('aria-label', 'Terminal input');
      this.inputEl.setAttribute('autocapitalize', 'off');
      this.inputEl.setAttribute('autocomplete', 'off');
      this.inputEl.setAttribute('autocorrect', 'off');
      this.inputEl.setAttribute('spellcheck', 'false');
      this.inputEl.setAttribute('enterkeyhint', 'send');
      this.inputEl.setAttribute('inputmode', 'text');
      Object.assign(this.inputEl.style, {
        position: 'absolute',
        left: '0',
        top: '0',
        width: '1px',
        height: '1px',
        fontSize: '16px', // >= 16px prevents iOS/mobile auto-zoom on focus
        lineHeight: '1',
        opacity: '0',
        color: 'transparent',
        background: 'transparent',
        caretColor: 'transparent',
        outline: 'none',
        border: 'none',
        padding: '0',
        margin: '0',
        resize: 'none',
        overflow: 'hidden',
        pointerEvents: 'none'
      });
      this.container.appendChild(this.inputEl);
      this._resetInputSentinel();
    }

    _resetInputSentinel() {
      if (!this.inputEl) return;
      this.inputEl.value = '\u200b';
      try {
        this.inputEl.setSelectionRange(1, 1);
      } catch (_) {}
    }

    _measureFont() {
      const ctx = this.ctx;
      ctx.font = `${this.fontSize}px ${this.fontFamily}`;
      const sample = 'WWWWWWWWWWMMMMMMMMMM';
      const w = ctx.measureText(sample).width / sample.length;
      this.charW = Math.max(5, w);
      this.lineH = Math.max(12, Math.ceil(this.fontSize * 1.38));
    }

    _createBuffer(rows, cols, withScrollback) {
      const lines = [];
      for (let r = 0; r < rows; r++) lines.push(makeRow(cols));
      return {
        lines,
        scrollback: withScrollback ? [] : null,
        cx: 0,
        cy: 0,
        savedCx: 0,
        savedCy: 0,
        savedAttr: null,
        scrollTop: 0,
        scrollBottom: rows - 1,
        wrapPending: false
      };
    }

    _resetState() {
      this.mainBuf = this._createBuffer(this.rows, this.cols, true);
      this.altBuf = this._createBuffer(this.rows, this.cols, false);
      this.buf = this.mainBuf;
      this.isAltScreen = false;
      this.viewportOffset = 0;

      this.attr = { fg: null, bg: null, flags: 0 };
      this.cursorVisible = true;
      this.cursorStyle = 'block'; // block | underline | bar
      this.cursorBlink = true;
      this.appCursorKeys = false;
      this.appKeypad = false;
      this.originMode = false;
      this.autoWrap = true;
      this.bracketedPaste = false;
      this.mouseMode = 0; // 0=off, 1000=normal, 1002=button, 1003=any
      this.mouseSGR = false;

      this.g0Charset = 'B';
      this.g1Charset = 'B';
      this.activeCharset = 0;
      this.lastPrintedChar = ' ';
      this.decoder = new TextDecoder('utf-8');
      this._mousePressedBtn = -1;

      this.pState = STATE_GROUND;
      this.escInter = '';
      this.csiPrefix = '';
      this.csiParams = '';
      this.csiInter = '';
      this.oscBuf = '';
      this.oscEsc = false;
      this.dcsEsc = false;
    }

    reset() {
      this._resetState();
      this._selection = null;
      this._scheduleRender();
    }

    clear() {
      const b = this.buf;
      for (let r = 0; r < this.rows; r++) {
        b.lines[r] = makeRow(this.cols);
      }
      if (b.scrollback) b.scrollback.length = 0;
      b.cx = 0;
      b.cy = 0;
      b.wrapPending = false;
      this.viewportOffset = 0;
      this._selection = null;
      this._scheduleRender();
    }

    focus() {
      this._resetInputSentinel();
      this.inputEl.focus({ preventScroll: true });
      try {
        this.inputEl.setSelectionRange(this.inputEl.value.length, this.inputEl.value.length);
      } catch (_) {}
    }

    focusKeyboard() {
      if (document.activeElement === this.inputEl) {
        this.inputEl.blur();
      }
      this.focus();
    }

    setCtrlModifier(active) {
      const next = !!active;
      if (this.ctrlModifier !== next) {
        this.ctrlModifier = next;
        this.onModifierChange({ ctrl: this.ctrlModifier });
      }
    }

    toggleCtrlModifier() {
      this.setCtrlModifier(!this.ctrlModifier);
      return this.ctrlModifier;
    }

    _emitData(seq) {
      if (!seq) return;
      this._selection = null;
      this.scrollToBottom();
      this._blinkOn = true;
      this.onData(seq);
      this._scheduleRender();
    }

    _applyCtrlToChar(ch) {
      if (!ch || ch.length !== 1) return ch;
      const upper = ch.toUpperCase().charCodeAt(0);
      if (upper >= 64 && upper <= 95) {
        return String.fromCharCode(upper - 64);
      }
      if (ch === ' ') return '\x00';
      if (ch === '/') return '\x1f';
      return ch;
    }

    _emitInputText(text) {
      if (!text) return;
      if (this.ctrlModifier && text.length === 1) {
        const ctrlSeq = this._applyCtrlToChar(text);
        this.setCtrlModifier(false);
        this._emitData(ctrlSeq);
        return;
      }
      if (this.ctrlModifier) this.setCtrlModifier(false);
      this._emitData(text.replace(/\r?\n/g, '\r'));
    }

    sendKey(key) {
      if (!key) return;
      const namedCtrl = {
        'Ctrl+C': '\x03',
        'Ctrl+D': '\x04',
        'Ctrl+Z': '\x1a',
        'Ctrl+L': '\x0c',
        'Ctrl+A': '\x01',
        'Ctrl+E': '\x05'
      };
      if (namedCtrl[key]) {
        if (this.ctrlModifier) this.setCtrlModifier(false);
        this._emitData(namedCtrl[key]);
        return;
      }

      const useCtrl = this.ctrlModifier;
      const seq = this._encodeKey({
        key,
        ctrlKey: useCtrl,
        altKey: false,
        shiftKey: false,
        metaKey: false
      });
      if (useCtrl) this.setCtrlModifier(false);
      if (seq && seq !== '__HANDLED__') {
        this._emitData(seq);
      } else if (typeof key === 'string') {
        this._emitData(key);
      }
    }

    setFontSize(px) {
      this.fontSize = Math.max(9, Math.min(24, Number(px) || 13.5));
      this._measureFont();
      this.fit();
      this._scheduleRender();
    }

    fit() {
      const rect = this.container.getBoundingClientRect();
      if (rect.width < 20 || rect.height < 20) return;

      this.dpr = window.devicePixelRatio || 1;
      const newCols = Math.max(20, Math.floor((rect.width - 6) / this.charW));
      const newRows = Math.max(6, Math.floor(rect.height / this.lineH));

      this.canvas.width = Math.max(1, Math.floor(rect.width * this.dpr));
      this.canvas.height = Math.max(1, Math.floor(rect.height * this.dpr));

      const changed = newCols !== this.cols || newRows !== this.rows;
      if (changed) {
        this._resizeGrid(newCols, newRows);
        this.onResize(this.cols, this.rows);
      }
      this._scheduleRender();
    }

    _resizeGrid(newCols, newRows) {
      const resizeBuf = (b) => {
        for (let i = 0; i < b.lines.length; i++) {
          b.lines[i] = resizeRow(b.lines[i], newCols);
        }
        if (newRows > b.lines.length) {
          const diff = newRows - b.lines.length;
          // Pull lines back from scrollback if available
          if (b.scrollback && b.scrollback.length > 0) {
            const pull = Math.min(diff, b.scrollback.length);
            for (let i = 0; i < pull; i++) {
              b.lines.unshift(resizeRow(b.scrollback.pop(), newCols));
              b.cy++;
            }
          }
          while (b.lines.length < newRows) {
            b.lines.push(makeRow(newCols));
          }
        } else if (newRows < b.lines.length) {
          let excess = b.lines.length - newRows;
          // Trim blank trailing lines below cursor first
          while (excess > 0 && b.lines.length - 1 > b.cy) {
            b.lines.pop();
            excess--;
          }
          // Push top lines into scrollback
          while (excess > 0) {
            const top = b.lines.shift();
            if (b.scrollback) {
              b.scrollback.push(top);
              if (b.scrollback.length > this.scrollbackLimit) b.scrollback.shift();
            }
            b.cy = Math.max(0, b.cy - 1);
            excess--;
          }
        }
        b.cx = Math.min(b.cx, newCols - 1);
        b.cy = Math.min(b.cy, newRows - 1);
        b.scrollTop = 0;
        b.scrollBottom = newRows - 1;
        b.wrapPending = false;
      };

      this.cols = newCols;
      this.rows = newRows;
      resizeBuf(this.mainBuf);
      resizeBuf(this.altBuf);
      if (this.buf.scrollback) {
        this.viewportOffset = Math.min(this.viewportOffset, this.buf.scrollback.length);
      } else {
        this.viewportOffset = 0;
      }
      this._selection = null;
    }

    scrollToBottom() {
      if (this.viewportOffset !== 0) {
        this.viewportOffset = 0;
        this._scheduleRender();
      }
    }

    scrollLines(delta) {
      if (this.isAltScreen || !this.buf.scrollback) return;
      const maxOff = this.buf.scrollback.length;
      const next = Math.max(0, Math.min(maxOff, this.viewportOffset + delta));
      if (next !== this.viewportOffset) {
        this.viewportOffset = next;
        this._scheduleRender();
      }
    }

    write(data) {
      let str;
      if (typeof data === 'string') {
        str = data;
      } else if (data instanceof Uint8Array) {
        str = this.decoder.decode(data, { stream: true });
      } else if (data instanceof ArrayBuffer) {
        str = this.decoder.decode(new Uint8Array(data), { stream: true });
      } else {
        return;
      }
      if (!str) return;
      this._parse(str);
      this._scheduleRender();
    }

    writeln(text) {
      this.write(text + '\r\n');
    }

    _parse(str) {
      for (let i = 0; i < str.length; i++) {
        let code = str.charCodeAt(i);
        // Handle surrogate pairs for emoji / supplementary Unicode
        let ch = str[i];
        if (code >= 0xd800 && code <= 0xdbff && i + 1 < str.length) {
          const nextCode = str.charCodeAt(i + 1);
          if (nextCode >= 0xdc00 && nextCode <= 0xdfff) {
            ch = str.slice(i, i + 2);
            code = ch.codePointAt(0);
            i++;
          }
        }

        // Control chars that execute in most states (except OSC/DCS payloads)
        if (this.pState !== STATE_OSC && this.pState !== STATE_DCS) {
          if (code === 0x18 || code === 0x1a) {
            this.pState = STATE_GROUND;
            continue;
          }
          if (code === 0x1b) {
            this.pState = STATE_ESC;
            this.escInter = '';
            continue;
          }
        }

        switch (this.pState) {
          case STATE_GROUND:
            if (code < 0x20 || code === 0x7f) {
              this._handleControl(code);
            } else {
              this._putChar(ch, code);
            }
            break;

          case STATE_ESC:
            if (code >= 0x20 && code <= 0x2f) {
              this.escInter += ch;
              this.pState = STATE_ESC_INTER;
            } else if (ch === '[') {
              this.pState = STATE_CSI;
              this.csiPrefix = '';
              this.csiParams = '';
              this.csiInter = '';
            } else if (ch === ']') {
              this.pState = STATE_OSC;
              this.oscBuf = '';
              this.oscEsc = false;
            } else if (ch === 'P' || ch === '_' || ch === '^' || ch === 'X') {
              this.pState = STATE_DCS;
              this.dcsEsc = false;
            } else {
              this._handleEsc(ch);
              this.pState = STATE_GROUND;
            }
            break;

          case STATE_ESC_INTER:
            if (code >= 0x20 && code <= 0x2f) {
              this.escInter += ch;
            } else {
              this._handleEscInter(this.escInter, ch);
              this.pState = STATE_GROUND;
            }
            break;

          case STATE_CSI:
            if (!this.csiPrefix && !this.csiParams && (ch === '?' || ch === '>' || ch === '=' || ch === '<')) {
              this.csiPrefix = ch;
            } else if ((code >= 0x30 && code <= 0x3b) || ch === ':') {
              if (this.csiParams.length < 128) this.csiParams += ch;
            } else if (code >= 0x20 && code <= 0x2f) {
              this.csiInter += ch;
              this.pState = STATE_CSI_INTER;
            } else if (code >= 0x40 && code <= 0x7e) {
              this._handleCsi(ch);
              this.pState = STATE_GROUND;
            } else if (code < 0x20) {
              this._handleControl(code);
            } else {
              this.pState = STATE_GROUND;
            }
            break;

          case STATE_CSI_INTER:
            if (code >= 0x20 && code <= 0x2f) {
              this.csiInter += ch;
            } else if (code >= 0x40 && code <= 0x7e) {
              this._handleCsi(ch);
              this.pState = STATE_GROUND;
            } else if (code < 0x20) {
              this._handleControl(code);
            } else {
              this.pState = STATE_GROUND;
            }
            break;

          case STATE_OSC:
            if (this.oscEsc) {
              this.oscEsc = false;
              if (ch === '\\') {
                this._handleOsc(this.oscBuf);
                this.pState = STATE_GROUND;
              } else {
                this.pState = STATE_GROUND;
              }
            } else if (code === 0x07) {
              this._handleOsc(this.oscBuf);
              this.pState = STATE_GROUND;
            } else if (code === 0x1b) {
              this.oscEsc = true;
            } else if (this.oscBuf.length < 4096) {
              this.oscBuf += ch;
            }
            break;

          case STATE_DCS:
            if (this.dcsEsc) {
              this.dcsEsc = false;
              if (ch === '\\') this.pState = STATE_GROUND;
            } else if (code === 0x1b) {
              this.dcsEsc = true;
            } else if (code === 0x07) {
              this.pState = STATE_GROUND;
            }
            break;
        }
      }
    }

    _handleControl(code) {
      const b = this.buf;
      switch (code) {
        case 0x07: // BEL
          this.onBell();
          break;
        case 0x08: // BS
          b.wrapPending = false;
          if (b.cx > 0) b.cx--;
          break;
        case 0x09: // HT
          b.wrapPending = false;
          b.cx = Math.min(this.cols - 1, (Math.floor(b.cx / 8) + 1) * 8);
          break;
        case 0x0a: // LF
        case 0x0b: // VT
        case 0x0c: // FF
          this._index();
          break;
        case 0x0d: // CR
          b.cx = 0;
          b.wrapPending = false;
          break;
        case 0x0e: // SO
          this.activeCharset = 1;
          break;
        case 0x0f: // SI
          this.activeCharset = 0;
          break;
      }
    }

    setAllowOsc52(allow) {
      this.allowOsc52 = !!allow;
    }

    _charWidth(codePoint) {
      return charWidth(codePoint);
    }

    _putChar(ch, codePoint) {
      const b = this.buf;
      const cs = this.activeCharset === 0 ? this.g0Charset : this.g1Charset;
      if (cs === '0' && DEC_GRAPHICS[ch]) {
        ch = DEC_GRAPHICS[ch];
      }

      const width = this._charWidth(codePoint);
      if (width === 0) {
        let targetRow = null;
        let targetCol = -1;
        if (b.wrapPending) {
          targetRow = b.lines[b.cy];
          targetCol = b.cx;
        } else if (b.cx > 0) {
          targetRow = b.lines[b.cy];
          targetCol = b.cx - 1;
        } else if (b.cy > 0 && b.lines[b.cy - 1].wrapped) {
          targetRow = b.lines[b.cy - 1];
          targetCol = this.cols - 1;
        }
        if (targetRow && targetCol >= 0) {
          if ((targetRow.flags[targetCol] & FLAG_WIDE_CONT) && targetCol > 0) {
            targetCol--;
          }
          const existing = targetRow.chars[targetCol];
          if (existing && existing.length < 16) {
            targetRow.chars[targetCol] = existing + ch;
          }
        }
        return;
      }

      const wide = width === 2;

      if (b.wrapPending || (wide && b.cx === this.cols - 1)) {
        if (this.autoWrap) {
          b.lines[b.cy].wrapped = true;
          b.cx = 0;
          b.wrapPending = false;
          this._index();
        } else {
          b.cx = this.cols - 1;
          b.wrapPending = false;
        }
      }

      const row = b.lines[b.cy];
      const cx = b.cx;

      // Clear orphaned half-cells when overwriting part of an existing wide glyph
      if ((row.flags[cx] & FLAG_WIDE_CONT) && cx > 0) {
        this._clearCell(row, cx - 1);
      }
      if (!wide && cx + 1 < this.cols && (row.flags[cx + 1] & FLAG_WIDE_CONT)) {
        this._clearCell(row, cx + 1);
      }
      if (wide && cx + 2 < this.cols && (row.flags[cx + 2] & FLAG_WIDE_CONT)) {
        this._clearCell(row, cx + 2);
      }

      row.chars[cx] = ch;
      row.fg[cx] = this.attr.fg;
      row.bg[cx] = this.attr.bg;
      row.flags[cx] = this.attr.flags;
      this.lastPrintedChar = ch;

      if (wide && cx + 1 < this.cols) {
        row.chars[cx + 1] = '';
        row.fg[cx + 1] = this.attr.fg;
        row.bg[cx + 1] = this.attr.bg;
        row.flags[cx + 1] = this.attr.flags | FLAG_WIDE_CONT;
      }

      if (cx + width >= this.cols) {
        b.cx = this.cols - 1;
        b.wrapPending = true;
      } else {
        b.cx = cx + width;
      }
    }

    _index() {
      const b = this.buf;
      b.wrapPending = false;
      if (b.cy === b.scrollBottom) {
        this._scrollUp(1);
      } else if (b.cy < this.rows - 1) {
        b.cy++;
      }
    }

    _reverseIndex() {
      const b = this.buf;
      b.wrapPending = false;
      if (b.cy === b.scrollTop) {
        this._scrollDown(1);
      } else if (b.cy > 0) {
        b.cy--;
      }
    }

    _scrollUp(count, top = this.buf.scrollTop, bottom = this.buf.scrollBottom) {
      const b = this.buf;
      const n = Math.min(count, bottom - top + 1);
      const fullScreen = top === 0 && bottom === this.rows - 1;
      for (let i = 0; i < n; i++) {
        const removed = b.lines.splice(top, 1)[0];
        if (fullScreen && b.scrollback) {
          b.scrollback.push(removed);
          if (b.scrollback.length > this.scrollbackLimit) {
            b.scrollback.shift();
          } else if (this.viewportOffset > 0) {
            this.viewportOffset = Math.min(this.viewportOffset + 1, b.scrollback.length);
          }
        }
        b.lines.splice(bottom, 0, makeRow(this.cols));
      }
    }

    _scrollDown(count, top = this.buf.scrollTop, bottom = this.buf.scrollBottom) {
      const b = this.buf;
      const n = Math.min(count, bottom - top + 1);
      for (let i = 0; i < n; i++) {
        b.lines.splice(bottom, 1);
        b.lines.splice(top, 0, makeRow(this.cols));
      }
    }

    _handleEsc(ch) {
      const b = this.buf;
      switch (ch) {
        case '7': // DECSC
          b.savedCx = b.cx;
          b.savedCy = b.cy;
          b.savedAttr = { ...this.attr };
          break;
        case '8': // DECRC
          b.cx = Math.min(this.cols - 1, b.savedCx);
          b.cy = Math.min(this.rows - 1, b.savedCy);
          b.wrapPending = false;
          if (b.savedAttr) this.attr = { ...b.savedAttr };
          break;
        case 'D': // IND
          this._index();
          break;
        case 'E': // NEL
          b.cx = 0;
          this._index();
          break;
        case 'M': // RI
          this._reverseIndex();
          break;
        case 'c': // RIS
          this._resetState();
          break;
        case '=':
          this.appKeypad = true;
          break;
        case '>':
          this.appKeypad = false;
          break;
      }
    }

    _handleEscInter(inter, ch) {
      if (inter === '(') this.g0Charset = ch;
      else if (inter === ')') this.g1Charset = ch;
    }

    _parseParams() {
      if (!this.csiParams) return [];
      return this.csiParams.split(';').map((s) => {
        if (s === '') return 0;
        const n = parseInt(s, 10);
        return Number.isNaN(n) ? 0 : n;
      });
    }

    _handleCsi(finalCh) {
      const b = this.buf;
      const prefix = this.csiPrefix;
      const inter = this.csiInter;
      const params = this._parseParams();
      const p1 = params[0] || 0;
      const p2 = params[1] || 0;

      if (prefix === '?') {
        if (finalCh === 'h' || finalCh === 'l') {
          const on = finalCh === 'h';
          for (const mode of params) this._setPrivateMode(mode, on);
        }
        return;
      }

      if (inter === ' ' && finalCh === 'q') {
        // DECSCUSR cursor style
        switch (p1) {
          case 0:
          case 1: this.cursorStyle = 'block'; this.cursorBlink = true; break;
          case 2: this.cursorStyle = 'block'; this.cursorBlink = false; break;
          case 3: this.cursorStyle = 'underline'; this.cursorBlink = true; break;
          case 4: this.cursorStyle = 'underline'; this.cursorBlink = false; break;
          case 5: this.cursorStyle = 'bar'; this.cursorBlink = true; break;
          case 6: this.cursorStyle = 'bar'; this.cursorBlink = false; break;
        }
        this._blinkOn = true;
        return;
      }

      if (prefix) return;

      switch (finalCh) {
        case 'A': // CUU
          b.wrapPending = false;
          b.cy = Math.max(b.cy >= b.scrollTop ? b.scrollTop : 0, b.cy - Math.max(1, p1));
          break;
        case 'B': // CUD
          b.wrapPending = false;
          b.cy = Math.min(b.cy <= b.scrollBottom ? b.scrollBottom : this.rows - 1, b.cy + Math.max(1, p1));
          break;
        case 'C': // CUF
          b.wrapPending = false;
          b.cx = Math.min(this.cols - 1, b.cx + Math.max(1, p1));
          break;
        case 'D': // CUB
          b.wrapPending = false;
          b.cx = Math.max(0, b.cx - Math.max(1, p1));
          break;
        case 'E': // CNL
          b.wrapPending = false;
          b.cx = 0;
          b.cy = Math.min(b.cy <= b.scrollBottom ? b.scrollBottom : this.rows - 1, b.cy + Math.max(1, p1));
          break;
        case 'F': // CPL
          b.wrapPending = false;
          b.cx = 0;
          b.cy = Math.max(b.cy >= b.scrollTop ? b.scrollTop : 0, b.cy - Math.max(1, p1));
          break;
        case 'G': // CHA
        case '`':
          b.wrapPending = false;
          b.cx = Math.max(0, Math.min(this.cols - 1, Math.max(1, p1) - 1));
          break;
        case 'H': // CUP
        case 'f': {
          b.wrapPending = false;
          const baseRow = this.originMode ? b.scrollTop : 0;
          const maxRow = this.originMode ? b.scrollBottom : this.rows - 1;
          b.cy = Math.max(baseRow, Math.min(maxRow, baseRow + Math.max(1, p1) - 1));
          b.cx = Math.max(0, Math.min(this.cols - 1, Math.max(1, p2) - 1));
          break;
        }
        case 'd': // VPA
          b.wrapPending = false;
          b.cy = Math.max(0, Math.min(this.rows - 1, Math.max(1, p1) - 1));
          break;
        case 'I': { // CHT
          b.wrapPending = false;
          const steps = Math.min(this.cols, Math.max(1, p1));
          b.cx = Math.min(this.cols - 1, (Math.floor(b.cx / 8) + steps) * 8);
          break;
        }
        case 'Z': { // CBT
          b.wrapPending = false;
          if (b.cx > 0) {
            const steps = Math.min(this.cols, Math.max(1, p1));
            b.cx = Math.max(0, (Math.floor((b.cx - 1) / 8) - (steps - 1)) * 8);
          }
          break;
        }
        case 'J': // ED
          this._eraseDisplay(p1);
          break;
        case 'K': // EL
          this._eraseLine(p1);
          break;
        case 'X': { // ECH
          const n = Math.max(1, p1);
          const row = b.lines[b.cy];
          for (let c = b.cx; c < Math.min(this.cols, b.cx + n); c++) {
            this._clearCell(row, c);
          }
          break;
        }
        case 'P': { // DCH
          const n = Math.max(1, p1);
          const row = b.lines[b.cy];
          for (let c = b.cx; c < this.cols; c++) {
            if (c + n < this.cols) copyCell(row, c, row, c + n);
            else this._clearCell(row, c);
          }
          break;
        }
        case '@': { // ICH
          const n = Math.max(1, p1);
          const row = b.lines[b.cy];
          for (let c = this.cols - 1; c >= b.cx; c--) {
            if (c - n >= b.cx) copyCell(row, c, row, c - n);
            else this._clearCell(row, c);
          }
          break;
        }
        case 'L': // IL
          if (b.cy >= b.scrollTop && b.cy <= b.scrollBottom) {
            this._scrollDown(Math.max(1, p1), b.cy, b.scrollBottom);
          }
          break;
        case 'M': // DL
          if (b.cy >= b.scrollTop && b.cy <= b.scrollBottom) {
            this._scrollUp(Math.max(1, p1), b.cy, b.scrollBottom);
          }
          break;
        case 'S': // SU
          this._scrollUp(Math.max(1, p1));
          break;
        case 'T': // SD
          this._scrollDown(Math.max(1, p1));
          break;
        case 'b': { // REP
          const n = Math.min(this.cols * 2, Math.max(1, p1));
          const cp = this.lastPrintedChar.codePointAt(0) || 32;
          for (let i = 0; i < n; i++) this._putChar(this.lastPrintedChar, cp);
          break;
        }
        case 'r': { // DECSTBM
          const top = Math.max(1, p1) - 1;
          const bottom = (p2 === 0 ? this.rows : p2) - 1;
          if (top < bottom && bottom < this.rows) {
            b.scrollTop = top;
            b.scrollBottom = bottom;
          } else {
            b.scrollTop = 0;
            b.scrollBottom = this.rows - 1;
          }
          b.cx = 0;
          b.cy = this.originMode ? b.scrollTop : 0;
          b.wrapPending = false;
          break;
        }
        case 's': // SCP
          b.savedCx = b.cx;
          b.savedCy = b.cy;
          break;
        case 'u': // RCP
          b.cx = Math.min(this.cols - 1, b.savedCx);
          b.cy = Math.min(this.rows - 1, b.savedCy);
          b.wrapPending = false;
          break;
        case 'm': // SGR
          this._handleSgr(this.csiParams);
          break;
        case 'n': // DSR
          if (p1 === 5) this.onData('\x1b[0n');
          else if (p1 === 6) this.onData(`\x1b[${b.cy + 1};${b.cx + 1}R`);
          break;
        case 'c': // DA1
          if (p1 === 0) this.onData('\x1b[?62;c');
          break;
      }
    }

    _clearCell(row, col) {
      row.chars[col] = ' ';
      row.fg[col] = null;
      row.bg[col] = this.attr.bg;
      row.flags[col] = 0;
    }

    _eraseLine(mode) {
      const b = this.buf;
      const row = b.lines[b.cy];
      if (mode === 0) {
        for (let c = b.cx; c < this.cols; c++) this._clearCell(row, c);
      } else if (mode === 1) {
        for (let c = 0; c <= b.cx; c++) this._clearCell(row, c);
      } else if (mode === 2) {
        for (let c = 0; c < this.cols; c++) this._clearCell(row, c);
      }
    }

    _clearRows(from, to, fillBg = true) {
      for (let r = from; r < to; r++) {
        this.buf.lines[r] = makeRow(this.cols);
        if (fillBg && this.attr.bg !== null) this.buf.lines[r].bg.fill(this.attr.bg);
      }
    }

    _eraseDisplay(mode) {
      const b = this.buf;
      if (mode === 0) {
        this._eraseLine(0);
        this._clearRows(b.cy + 1, this.rows);
      } else if (mode === 1) {
        this._clearRows(0, b.cy);
        this._eraseLine(1);
      } else if (mode === 2) {
        this._clearRows(0, this.rows);
      } else if (mode === 3 && b.scrollback) {
        b.scrollback.length = 0;
        this.viewportOffset = 0;
      }
    }

    _setPrivateMode(mode, on) {
      switch (mode) {
        case 1:
          this.appCursorKeys = on;
          break;
        case 6:
          this.originMode = on;
          this.buf.cx = 0;
          this.buf.cy = on ? this.buf.scrollTop : 0;
          break;
        case 7:
          this.autoWrap = on;
          break;
        case 25:
          this.cursorVisible = on;
          break;
        case 47:
        case 1047:
          this._switchAltScreen(on, false);
          break;
        case 1049:
          this._switchAltScreen(on, true);
          break;
        case 1000:
        case 1002:
        case 1003:
          this.mouseMode = on ? mode : 0;
          break;
        case 1006:
          this.mouseSGR = on;
          break;
        case 2004:
          this.bracketedPaste = on;
          break;
      }
    }

    _switchAltScreen(enter, saveCursor) {
      if (enter && !this.isAltScreen) {
        if (saveCursor) {
          this.mainBuf.savedCx = this.mainBuf.cx;
          this.mainBuf.savedCy = this.mainBuf.cy;
          this.mainBuf.savedAttr = { ...this.attr };
        }
        this.isAltScreen = true;
        this.buf = this.altBuf;
        this._clearRows(0, this.rows, false);
        this.altBuf.cx = 0;
        this.altBuf.cy = 0;
        this.altBuf.scrollTop = 0;
        this.altBuf.scrollBottom = this.rows - 1;
        this.altBuf.wrapPending = false;
        this.viewportOffset = 0;
        this._selection = null;
      } else if (!enter && this.isAltScreen) {
        this.isAltScreen = false;
        this.buf = this.mainBuf;
        if (saveCursor) {
          this.mainBuf.cx = Math.min(this.cols - 1, this.mainBuf.savedCx);
          this.mainBuf.cy = Math.min(this.rows - 1, this.mainBuf.savedCy);
          if (this.mainBuf.savedAttr) this.attr = { ...this.mainBuf.savedAttr };
        }
        this.mainBuf.wrapPending = false;
        this._selection = null;
      }
    }

    _applyExtColor(isFg, mode, vals) {
      let color;
      if (mode === 5 && vals.length >= 1 && vals[0] >= 0) {
        color = Math.max(0, Math.min(255, vals[0] || 0));
      } else if (mode === 2 && vals.length >= 3) {
        const off = vals.length >= 4 ? 1 : 0; // optional colorspace id in colon form
        color = rgbHex(vals[off] || 0, vals[off + 1] || 0, vals[off + 2] || 0);
      } else {
        return;
      }
      if (isFg) this.attr.fg = color;
      else this.attr.bg = color;
    }

    _handleSgr(raw) {
      if (!raw) {
        this.attr = { fg: null, bg: null, flags: 0 };
        return;
      }
      const tokens = raw.split(';');
      for (let i = 0; i < tokens.length; i++) {
        const tok = tokens[i];
        if (tok.includes(':')) {
          const sub = tok.split(':').map((x) => (x === '' ? -1 : parseInt(x, 10)));
          if (sub[0] === 4) {
            if (sub[1] === 0) this.attr.flags &= ~FLAG_UNDERLINE;
            else this.attr.flags |= FLAG_UNDERLINE;
          } else if (sub[0] === 38 || sub[0] === 48) {
            this._applyExtColor(sub[0] === 38, sub[1], sub.slice(2));
          }
          continue;
        }

        const p = tok === '' ? 0 : parseInt(tok, 10);
        if (Number.isNaN(p)) continue;

        if (p === 0) this.attr = { fg: null, bg: null, flags: 0 };
        else if (SGR_ON[p]) this.attr.flags |= SGR_ON[p];
        else if (SGR_OFF[p]) this.attr.flags &= ~SGR_OFF[p];
        else if (p >= 30 && p <= 37) this.attr.fg = p - 30;
        else if (p === 39) this.attr.fg = null;
        else if (p >= 40 && p <= 47) this.attr.bg = p - 40;
        else if (p === 49) this.attr.bg = null;
        else if (p >= 90 && p <= 97) this.attr.fg = p - 90 + 8;
        else if (p >= 100 && p <= 107) this.attr.bg = p - 100 + 8;
        else if (p === 38 || p === 48) {
          const mode = parseInt(tokens[i + 1], 10);
          if (mode === 5 && i + 2 < tokens.length) {
            this._applyExtColor(p === 38, 5, [parseInt(tokens[i + 2], 10) || 0]);
            i += 2;
          } else if (mode === 2 && i + 4 < tokens.length) {
            this._applyExtColor(p === 38, 2, [
              parseInt(tokens[i + 2], 10) || 0,
              parseInt(tokens[i + 3], 10) || 0,
              parseInt(tokens[i + 4], 10) || 0
            ]);
            i += 4;
          }
        }
      }
    }

    _handleOsc(payload) {
      const sep = payload.indexOf(';');
      if (sep < 0) return;
      const code = payload.slice(0, sep);
      const val = payload.slice(sep + 1);
      if (code === '0' || code === '2') {
        this.onTitle(val);
      } else if (code === '52') {
        if (!this.allowOsc52) return;
        const parts = val.split(';');
        if (parts.length >= 2 && parts[1] && parts[1] !== '?') {
          try {
            const bytes = Uint8Array.from(atob(parts[1]), (c) => c.charCodeAt(0));
            const decoded = UTF8_DECODER.decode(bytes);
            if (navigator.clipboard && navigator.clipboard.writeText) {
              navigator.clipboard.writeText(decoded).catch(() => {});
            }
          } catch (_) {
            // ignore invalid base64
          }
        }
      }
    }

    // ---- Rendering ----
    _scheduleRender() {
      this._dirty = true;
      if (this._rafId === null) {
        this._rafId = requestAnimationFrame(() => {
          this._rafId = null;
          if (this._dirty) {
            this._dirty = false;
            this._render();
          }
        });
      }
    }

    _resolveColor(val, isFg, bold) {
      if (val === null) return isFg ? THEME.fg : THEME.bg;
      if (typeof val === 'number') {
        const idx = isFg && bold && val < 8 ? val + 8 : val;
        return PALETTE_256[idx] || (isFg ? THEME.fg : THEME.bg);
      }
      return val;
    }

    _getLineAtViewportRow(vr) {
      const b = this.buf;
      const sbLen = b.scrollback ? b.scrollback.length : 0;
      const absIdx = sbLen - this.viewportOffset + vr;
      if (absIdx < sbLen) return b.scrollback[absIdx];
      return b.lines[absIdx - sbLen];
    }

    _normalizedSelection() {
      if (!this._selection) return null;
      const s = this._selection;
      if (
        s.startRow > s.endRow ||
        (s.startRow === s.endRow && s.startCol > s.endCol)
      ) {
        return {
          startRow: s.endRow,
          startCol: s.endCol,
          endRow: s.startRow,
          endCol: s.startCol
        };
      }
      return s;
    }

    _isCellSelected(absRow, col, sel) {
      if (!sel) return false;
      if (absRow < sel.startRow || absRow > sel.endRow) return false;
      if (sel.startRow === sel.endRow) return col >= sel.startCol && col <= sel.endCol;
      if (absRow === sel.startRow) return col >= sel.startCol;
      if (absRow === sel.endRow) return col <= sel.endCol;
      return true;
    }

    _render() {
      const ctx = this.ctx;
      const dpr = this.dpr;
      const cw = this.charW;
      const lh = this.lineH;
      const w = this.canvas.width / dpr;
      const h = this.canvas.height / dpr;

      ctx.save();
      ctx.scale(dpr, dpr);
      ctx.fillStyle = THEME.bg;
      ctx.fillRect(0, 0, w, h);

      ctx.textBaseline = 'top';
      const baseFont = `${this.fontSize}px ${this.fontFamily}`;
      const boldFont = `700 ${this.fontSize}px ${this.fontFamily}`;
      const italicFont = `italic ${this.fontSize}px ${this.fontFamily}`;
      const boldItalicFont = `italic 700 ${this.fontSize}px ${this.fontFamily}`;
      const textYOffset = Math.floor((lh - this.fontSize) * 0.45);

      const b = this.buf;
      const sbLen = b.scrollback ? b.scrollback.length : 0;
      const sel = this._normalizedSelection();

      for (let vr = 0; vr < this.rows; vr++) {
        const row = this._getLineAtViewportRow(vr);
        if (!row) continue;
        const y = vr * lh;
        const absRow = sbLen - this.viewportOffset + vr;

        // Pass 1: Backgrounds & Selection
        for (let c = 0; c < this.cols; c++) {
          const flags = row.flags[c];
          const inverse = (flags & FLAG_INVERSE) !== 0;
          const bgColor = inverse
            ? this._resolveColor(row.fg[c], true, (flags & FLAG_BOLD) !== 0)
            : row.bg[c] !== null
              ? this._resolveColor(row.bg[c], false, false)
              : null;

          if (bgColor) {
            ctx.fillStyle = bgColor;
            ctx.fillRect(Math.floor(c * cw), y, Math.ceil(cw) + 0.5, lh);
          }

          if (sel && this._isCellSelected(absRow, c, sel)) {
            ctx.fillStyle = THEME.selection;
            ctx.fillRect(Math.floor(c * cw), y, Math.ceil(cw) + 0.5, lh);
          }
        }

        // Pass 2: Glyphs & Decorations
        let curFont = '';
        for (let c = 0; c < this.cols; c++) {
          const flags = row.flags[c];
          if (flags & FLAG_WIDE_CONT) continue;
          const ch = row.chars[c];
          const hasDeco = (flags & (FLAG_UNDERLINE | FLAG_STRIKE)) !== 0;
          if ((!ch || ch === ' ') && !hasDeco) continue;
          if (flags & FLAG_HIDDEN) continue;

          const bold = (flags & FLAG_BOLD) !== 0;
          const italic = (flags & FLAG_ITALIC) !== 0;
          const inverse = (flags & FLAG_INVERSE) !== 0;
          const dim = (flags & FLAG_DIM) !== 0;

          const fgColor = inverse
            ? this._resolveColor(row.bg[c], false, false)
            : this._resolveColor(row.fg[c], true, bold);

          const wantFont = bold
            ? (italic ? boldItalicFont : boldFont)
            : (italic ? italicFont : baseFont);
          if (wantFont !== curFont) {
            ctx.font = wantFont;
            curFont = wantFont;
          }

          ctx.globalAlpha = dim ? 0.55 : 1.0;
          ctx.fillStyle = fgColor;

          const x = c * cw;
          if (ch && ch !== ' ') {
            ctx.fillText(ch, x, y + textYOffset);
          }
          if (flags & FLAG_UNDERLINE) {
            ctx.fillRect(x, y + lh - 2, cw, 1);
          }
          if (flags & FLAG_STRIKE) {
            ctx.fillRect(x, y + Math.floor(lh * 0.52), cw, 1);
          }
        }
        ctx.globalAlpha = 1.0;
      }

      // Draw Cursor (only when pinned at live bottom)
      if (this.cursorVisible && this.viewportOffset === 0) {
        const cx = b.cx * cw;
        const cy = b.cy * lh;
        if (!this._focused) {
          ctx.strokeStyle = THEME.cursor;
          ctx.lineWidth = 1.25;
          ctx.strokeRect(cx + 0.5, cy + 0.5, cw - 1, lh - 1);
        } else if (this._blinkOn || !this.cursorBlink) {
          ctx.fillStyle = THEME.cursor;
          if (this.cursorStyle === 'underline') {
            ctx.fillRect(cx, cy + lh - 2.5, cw, 2.5);
          } else if (this.cursorStyle === 'bar') {
            ctx.fillRect(cx, cy + 1, 2, lh - 2);
          } else {
            ctx.fillRect(cx, cy, cw, lh);
            const row = b.lines[b.cy];
            const ch = row && row.chars[b.cx];
            if (ch && ch !== ' ') {
              ctx.font = baseFont;
              ctx.fillStyle = THEME.cursorText;
              ctx.fillText(ch, cx, cy + textYOffset);
            }
          }
        }
      }

      // Draw subtle scrollback indicator
      if (!this.isAltScreen && sbLen > 0) {
        const total = sbLen + this.rows;
        const thumbH = Math.max(24, (this.rows / total) * h);
        const progress = 1 - this.viewportOffset / sbLen;
        const thumbY = progress * (h - thumbH);
        ctx.fillStyle = THEME.scrollbar;
        ctx.fillRect(w - 4, thumbY, 3, thumbH);
      }

      ctx.restore();
    }

    // ---- Selection & Clipboard ----
    getSelection() {
      const sel = this._normalizedSelection();
      if (!sel) return '';
      const b = this.buf;
      const sbLen = b.scrollback ? b.scrollback.length : 0;
      const getAbsRow = (idx) => (idx < sbLen ? b.scrollback[idx] : b.lines[idx - sbLen]);

      const out = [];
      for (let r = sel.startRow; r <= sel.endRow; r++) {
        const row = getAbsRow(r);
        if (!row) continue;
        const c0 = r === sel.startRow ? sel.startCol : 0;
        const c1 = r === sel.endRow ? sel.endCol : this.cols - 1;
        let line = '';
        for (let c = c0; c <= c1; c++) {
          if (row.flags[c] & FLAG_WIDE_CONT) continue;
          line += row.chars[c] || ' ';
        }
        if (r !== sel.endRow && !row.wrapped) {
          out.push(line.replace(/\s+$/, '') + '\n');
        } else if (r === sel.endRow) {
          out.push(line.replace(/\s+$/, ''));
        } else {
          out.push(line);
        }
      }
      return out.join('');
    }

    copySelection() {
      const text = this.getSelection();
      if (!text) return false;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(() => this.onCopy(text)).catch(() => {});
      }
      return true;
    }

    pasteText(text) {
      if (!text) return;
      const normalized = text.replace(/\r?\n/g, '\r');
      this.scrollToBottom();
      if (this.bracketedPaste) {
        const safe = normalized.replace(/(?:\x1b\[|\x9b)20[01]~/g, '');
        this.onData('\x1b[200~' + safe + '\x1b[201~');
      } else {
        this.onData(normalized);
      }
    }

    // ---- Input & Events ----
    _cellFromMouseEvent(e) {
      const rect = this.canvas.getBoundingClientRect();
      const x = Math.max(0, e.clientX - rect.left);
      const y = Math.max(0, e.clientY - rect.top);
      const col = Math.max(0, Math.min(this.cols - 1, Math.floor(x / this.charW)));
      const row = Math.max(0, Math.min(this.rows - 1, Math.floor(y / this.lineH)));
      return { col, row };
    }

    _sendMouseReport(buttonCode, col, row, release) {
      const cx = col + 1;
      const cy = row + 1;
      if (this.mouseSGR) {
        this.onData(`\x1b[<${buttonCode};${cx};${cy}${release ? 'm' : 'M'}`);
      } else if (cx <= 223 && cy <= 223) {
        const b = release ? 3 : buttonCode;
        this.onData(
          '\x1b[M' +
            String.fromCharCode(32 + b) +
            String.fromCharCode(32 + cx) +
            String.fromCharCode(32 + cy)
        );
      }
    }

    _encodeKey(e) {
      const ctrl = e.ctrlKey;
      const alt = e.altKey;
      const shift = e.shiftKey;
      const meta = e.metaKey;
      if (meta) return null;

      // Copy / Paste shortcuts
      if (ctrl && shift && (e.key === 'C' || e.key === 'c')) {
        this.copySelection();
        return '__HANDLED__';
      }
      if (ctrl && shift && (e.key === 'V' || e.key === 'v')) {
        if (navigator.clipboard && navigator.clipboard.readText) {
          navigator.clipboard.readText().then((t) => this.pasteText(t)).catch(() => {});
        }
        return '__HANDLED__';
      }

      // Local scrollback navigation
      if (shift && e.key === 'PageUp') {
        this.scrollLines(Math.max(1, this.rows - 2));
        return '__HANDLED__';
      }
      if (shift && e.key === 'PageDown') {
        this.scrollLines(-Math.max(1, this.rows - 2));
        return '__HANDLED__';
      }

      const modParam = 1 + (shift ? 1 : 0) + (alt ? 2 : 0) + (ctrl ? 4 : 0);
      const hasMod = modParam > 1;

      if (e.key === 'Enter') return alt ? '\x1b\r' : '\r';
      if (e.key === 'Backspace') return ctrl ? '\x08' : (alt ? '\x1b\x7f' : '\x7f');
      if (e.key === 'Tab') return shift ? '\x1b[Z' : '\t';
      if (e.key === 'Escape') return '\x1b';
      if (CURSOR_KEYS[e.key]) {
        const k = CURSOR_KEYS[e.key];
        return hasMod ? `\x1b[1;${modParam}${k}` : (this.appCursorKeys ? `\x1bO${k}` : `\x1b[${k}`);
      }
      if (SS3_FKEYS[e.key]) {
        const k = SS3_FKEYS[e.key];
        return hasMod ? `\x1b[1;${modParam}${k}` : `\x1bO${k}`;
      }
      if (TILDE_KEYS[e.key]) {
        const n = TILDE_KEYS[e.key];
        return hasMod ? `\x1b[${n};${modParam}~` : `\x1b[${n}~`;
      }

      if (e.key.length === 1) {
        const ch = e.key;
        if (ctrl && !alt) {
          const upper = ch.toUpperCase().charCodeAt(0);
          if (upper >= 64 && upper <= 95) {
            return String.fromCharCode(upper - 64);
          }
          if (ch === ' ') return '\x00';
          if (ch === '/') return '\x1f';
        }
        if (alt && !ctrl) {
          return '\x1b' + ch;
        }
        if (!ctrl && !alt) {
          return ch;
        }
      }
      return null;
    }

    _bindEvents() {
      this._onKeyDown = (e) => {
        if (e.isComposing || e.keyCode === 229 || e.key === 'Unidentified' || e.key === 'Process') return;
        const syntheticCtrl = this.ctrlModifier && !e.ctrlKey && e.key !== 'Control' && e.key !== 'Shift' && e.key !== 'Alt' && e.key !== 'Meta';
        const keyEvt = syntheticCtrl
          ? { key: e.key, ctrlKey: true, altKey: e.altKey, shiftKey: e.shiftKey, metaKey: e.metaKey }
          : e;
        const seq = this._encodeKey(keyEvt);
        if (seq === null) return;
        e.preventDefault();
        e.stopPropagation();
        if (syntheticCtrl) this.setCtrlModifier(false);
        if (seq === '__HANDLED__') return;
        this._emitData(seq);
      };

      this._onCompositionStart = () => {
        this._composing = true;
      };

      this._onCompositionEnd = (e) => {
        this._composing = false;
        const clean = (e.data || '').replace(/\u200b/g, '');
        if (clean) {
          this._emitInputText(clean);
        }
        this._skipNextInput = true;
        this._resetInputSentinel();
        queueMicrotask(() => {
          this._skipNextInput = false;
        });
      };

      this._onBeforeInput = (e) => {
        if (this._composing) return;
        const it = e.inputType || '';
        if (it === 'deleteContentBackward') {
          e.preventDefault();
          const useCtrl = this.ctrlModifier;
          if (useCtrl) this.setCtrlModifier(false);
          this._emitData(useCtrl ? '\x08' : '\x7f');
          this._skipNextInput = true;
          this._resetInputSentinel();
          queueMicrotask(() => {
            this._skipNextInput = false;
          });
        } else if (it === 'deleteContentForward') {
          e.preventDefault();
          if (this.ctrlModifier) this.setCtrlModifier(false);
          this._emitData('\x1b[3~');
          this._skipNextInput = true;
          this._resetInputSentinel();
          queueMicrotask(() => {
            this._skipNextInput = false;
          });
        } else if (it === 'insertLineBreak' || it === 'insertParagraph') {
          e.preventDefault();
          if (this.ctrlModifier) this.setCtrlModifier(false);
          this._emitData('\r');
          this._skipNextInput = true;
          this._resetInputSentinel();
          queueMicrotask(() => {
            this._skipNextInput = false;
          });
        }
      };

      this._onInput = (e) => {
        if (this._composing) return;
        if (this._skipNextInput) {
          this._skipNextInput = false;
          this._resetInputSentinel();
          return;
        }
        const it = e.inputType || '';
        const raw = this.inputEl.value || '';
        const clean = raw.replace(/\u200b/g, '');
        this._resetInputSentinel();

        if (it === 'deleteContentBackward' || (raw === '' && clean === '')) {
          const useCtrl = this.ctrlModifier;
          if (useCtrl) this.setCtrlModifier(false);
          this._emitData(useCtrl ? '\x08' : '\x7f');
          return;
        }
        if (it === 'insertLineBreak' || it === 'insertParagraph') {
          if (this.ctrlModifier) this.setCtrlModifier(false);
          this._emitData('\r');
          return;
        }
        if (it === 'insertFromPaste') {
          if (clean) this.pasteText(clean);
          return;
        }
        if (clean) {
          this._emitInputText(clean);
        }
      };

      this._onPaste = (e) => {
        const text = (e.clipboardData || window.clipboardData)?.getData('text');
        if (text) {
          e.preventDefault();
          this.pasteText(text);
          this._resetInputSentinel();
        }
      };

      this._onFocus = () => {
        this._focused = true;
        this._blinkOn = true;
        this._resetInputSentinel();
        this._scheduleRender();
      };

      this._onBlur = () => {
        this._focused = false;
        this._composing = false;
        this._scheduleRender();
      };

      this._onTouchStart = (e) => {
        this._lastTouchTime = Date.now();
        if (e.touches.length !== 1) {
          this._touchState = null;
          return;
        }
        const t = e.touches[0];
        this._touchState = {
          startX: t.clientX,
          startY: t.clientY,
          lastY: t.clientY,
          accumY: 0,
          moved: false
        };
      };

      this._onTouchMove = (e) => {
        if (!this._touchState || e.touches.length !== 1) return;
        const t = e.touches[0];
        const ts = this._touchState;
        const dy = t.clientY - ts.lastY;
        ts.lastY = t.clientY;
        if (!ts.moved && (Math.abs(t.clientY - ts.startY) > 8 || Math.abs(t.clientX - ts.startX) > 8)) {
          ts.moved = true;
        }
        if (!ts.moved) return;

        e.preventDefault();
        ts.accumY += dy;
        const stepPx = Math.max(12, this.lineH);
        const steps = Math.trunc(ts.accumY / stepPx);
        if (steps === 0) return;
        ts.accumY -= steps * stepPx;

        const up = steps > 0; // dragging finger down reveals older lines above
        const count = Math.abs(steps);
        if (this.mouseMode) {
          const { col, row } = this._cellFromMouseEvent(t);
          for (let i = 0; i < count; i++) {
            this._sendMouseReport(up ? 64 : 65, col, row, false);
          }
          return;
        }
        if (this.isAltScreen) {
          const seq = up
            ? (this.appCursorKeys ? '\x1bOA' : '\x1b[A')
            : (this.appCursorKeys ? '\x1bOB' : '\x1b[B');
          this.onData(seq.repeat(count));
          return;
        }
        this.scrollLines(steps);
      };

      this._onTouchEnd = () => {
        this._lastTouchTime = Date.now();
        const wasTap = this._touchState && !this._touchState.moved;
        this._touchState = null;
        if (wasTap) {
          this.focus();
        }
      };

      this._onMouseDown = (e) => {
        if (Date.now() - this._lastTouchTime < 500) return;
        e.preventDefault();
        this.focus();
        const { col, row } = this._cellFromMouseEvent(e);

        if (this.mouseMode && !e.shiftKey) {
          e.preventDefault();
          const btn = e.button === 0 ? 0 : e.button === 1 ? 1 : 2;
          this._mousePressedBtn = btn;
          this._sendMouseReport(btn, col, row, false);
          return;
        }
        this._mousePressedBtn = -1;

        if (e.button === 0) {
          const sbLen = this.buf.scrollback ? this.buf.scrollback.length : 0;
          const absRow = sbLen - this.viewportOffset + row;
          const now = Date.now();
          if (now - this._lastClickTime < 350) this._clickCount++;
          else this._clickCount = 1;
          this._lastClickTime = now;

          if (this._clickCount === 2) {
            // Double-click: select word
            const line = this._getLineAtViewportRow(row);
            if (line) {
              let c0 = col;
              let c1 = col;
              const isWord = (ch) => ch && /[\w./:@~-]/.test(ch);
              while (c0 > 0 && isWord(line.chars[c0 - 1])) c0--;
              while (c1 < this.cols - 1 && isWord(line.chars[c1 + 1])) c1++;
              this._selection = { startRow: absRow, startCol: c0, endRow: absRow, endCol: c1 };
              this._selecting = false;
              this._scheduleRender();
            }
            return;
          }
          if (this._clickCount >= 3) {
            // Triple-click: select full line
            this._selection = { startRow: absRow, startCol: 0, endRow: absRow, endCol: this.cols - 1 };
            this._selecting = false;
            this._scheduleRender();
            return;
          }

          this._selecting = true;
          this._selection = { startRow: absRow, startCol: col, endRow: absRow, endCol: col };
          this._scheduleRender();
        }
      };

      this._onMouseMove = (e) => {
        if (!this.canvas.isConnected) return;
        if (this.mouseMode && !e.shiftKey) {
          if (this.mouseMode === 1002 && this._mousePressedBtn >= 0) {
            const { col, row } = this._cellFromMouseEvent(e);
            this._sendMouseReport(32 + this._mousePressedBtn, col, row, false);
            return;
          }
          if (this.mouseMode === 1003 && (e.target === this.canvas || this._mousePressedBtn >= 0)) {
            const { col, row } = this._cellFromMouseEvent(e);
            const btnCode = this._mousePressedBtn >= 0 ? 32 + this._mousePressedBtn : 35;
            this._sendMouseReport(btnCode, col, row, false);
            return;
          }
        }
        if (this._selecting && this._selection) {
          const { col, row } = this._cellFromMouseEvent(e);
          const sbLen = this.buf.scrollback ? this.buf.scrollback.length : 0;
          this._selection.endRow = sbLen - this.viewportOffset + row;
          this._selection.endCol = col;
          this._scheduleRender();
        }
      };

      this._onMouseUp = (e) => {
        if (this._mousePressedBtn >= 0) {
          const btn = this._mousePressedBtn;
          this._mousePressedBtn = -1;
          if (this.mouseMode && this.canvas.isConnected) {
            const { col, row } = this._cellFromMouseEvent(e);
            this._sendMouseReport(btn, col, row, true);
          }
          return;
        }
        if (this._selecting) {
          this._selecting = false;
          if (
            this._selection &&
            this._selection.startRow === this._selection.endRow &&
            this._selection.startCol === this._selection.endCol
          ) {
            this._selection = null;
            this._scheduleRender();
          }
        }
      };

      this._onWheel = (e) => {
        e.preventDefault();
        const { col, row } = this._cellFromMouseEvent(e);
        const up = e.deltaY < 0;
        if (this.mouseMode && !e.shiftKey) {
          this._sendMouseReport(up ? 64 : 65, col, row, false);
          return;
        }
        if (this.isAltScreen) {
          const seq = up
            ? (this.appCursorKeys ? '\x1bOA' : '\x1b[A')
            : (this.appCursorKeys ? '\x1bOB' : '\x1b[B');
          this.onData(seq + seq + seq);
          return;
        }
        const lines = Math.max(1, Math.round(Math.abs(e.deltaY) / 30));
        this.scrollLines(up ? lines : -lines);
      };

      this._unbinds = [];
      const listen = (target, ev, fn, opts) => {
        target.addEventListener(ev, fn, opts);
        this._unbinds.push(() => target.removeEventListener(ev, fn, opts));
      };
      listen(this.inputEl, 'keydown', this._onKeyDown);
      listen(this.inputEl, 'compositionstart', this._onCompositionStart);
      listen(this.inputEl, 'compositionend', this._onCompositionEnd);
      listen(this.inputEl, 'beforeinput', this._onBeforeInput);
      listen(this.inputEl, 'input', this._onInput);
      listen(this.inputEl, 'paste', this._onPaste);
      listen(this.inputEl, 'focus', this._onFocus);
      listen(this.inputEl, 'blur', this._onBlur);
      listen(this.canvas, 'touchstart', this._onTouchStart, { passive: true });
      listen(this.canvas, 'touchmove', this._onTouchMove, { passive: false });
      listen(this.canvas, 'touchend', this._onTouchEnd, { passive: true });
      listen(this.canvas, 'mousedown', this._onMouseDown);
      listen(window, 'mousemove', this._onMouseMove);
      listen(window, 'mouseup', this._onMouseUp);
      listen(this.canvas, 'wheel', this._onWheel, { passive: false });

      if (window.visualViewport) {
        this._onVisualViewport = () => {
          if (this._vvRafId !== null) return;
          this._vvRafId = requestAnimationFrame(() => {
            this._vvRafId = null;
            this.fit();
          });
        };
        listen(window.visualViewport, 'resize', this._onVisualViewport);
      }

      this._resizeObserver = new ResizeObserver(() => this.fit());
      this._resizeObserver.observe(this.container);
    }

    destroy() {
      clearInterval(this._blinkTimer);
      if (this._rafId !== null) cancelAnimationFrame(this._rafId);
      if (this._vvRafId !== null) cancelAnimationFrame(this._vvRafId);
      if (this._resizeObserver) this._resizeObserver.disconnect();
      for (const unbind of this._unbinds) unbind();
      this._unbinds = [];
      this.container.innerHTML = '';
    }
  }

  global.OmamoxTerminal = OmamoxTerminal;
})(window);
