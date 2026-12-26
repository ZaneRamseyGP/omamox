#include "vt_terminal.h"

#include <algorithm>
#include <cstring>
#include <vector>

namespace omamox {

namespace {

GhosttyColorRgb toGhosttyRgb(const QColor& c) {
    return GhosttyColorRgb{
        static_cast<uint8_t>(c.red()),
        static_cast<uint8_t>(c.green()),
        static_cast<uint8_t>(c.blue()),
    };
}

void build256Palette(const std::array<QColor, 16>& ansi16, GhosttyColorRgb out[256]) {
    for (int i = 0; i < 16; ++i) {
        out[i] = toGhosttyRgb(ansi16[static_cast<size_t>(i)]);
    }
    static constexpr uint8_t kCube[6] = {0, 95, 135, 175, 215, 255};
    for (int i = 0; i < 216; ++i) {
        const int r = i / 36;
        const int g = (i / 6) % 6;
        const int b = i % 6;
        out[16 + i] = GhosttyColorRgb{kCube[r], kCube[g], kCube[b]};
    }
    for (int i = 0; i < 24; ++i) {
        const uint8_t v = static_cast<uint8_t>(8 + i * 10);
        out[232 + i] = GhosttyColorRgb{v, v, v};
    }
}

} // namespace

VtTerminal::VtTerminal(uint16_t cols, uint16_t rows) {
    cols = std::max<uint16_t>(cols, 1);
    rows = std::max<uint16_t>(rows, 1);

    ghostty_terminal_new(nullptr, &m_term, cols, rows);
    ghostty_render_state_new(nullptr, &m_renderState);
    ghostty_render_state_row_iterator_new(nullptr, &m_rowIter);
    ghostty_render_state_row_cells_new(nullptr, &m_rowCells);
    ghostty_key_encoder_new(nullptr, &m_keyEncoder);
    ghostty_key_event_new(nullptr, &m_keyEvent);

    if (m_term) {
        const size_t maxScrollbackLines = 10000;
        ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_LINES, &maxScrollbackLines);
        ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_USERDATA, this);
        ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_WRITE_PTY,
                             reinterpret_cast<const void*>(&VtTerminal::onWritePty));
        ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_TITLE_CHANGED,
                             reinterpret_cast<const void*>(&VtTerminal::onTitleChanged));
    }
}

VtTerminal::~VtTerminal() {
    ghostty_key_event_free(m_keyEvent);
    ghostty_key_encoder_free(m_keyEncoder);
    ghostty_render_state_row_cells_free(m_rowCells);
    ghostty_render_state_row_iterator_free(m_rowIter);
    ghostty_render_state_free(m_renderState);
    ghostty_terminal_free(m_term);
}

void VtTerminal::onWritePty(GhosttyTerminal, void* userdata, const uint8_t* data, size_t len) {
    auto* self = static_cast<VtTerminal*>(userdata);
    if (self && self->m_writePtyCb && data && len > 0) {
        self->m_writePtyCb(QByteArray(reinterpret_cast<const char*>(data), static_cast<qsizetype>(len)));
    }
}

void VtTerminal::onTitleChanged(GhosttyTerminal term, void* userdata) {
    auto* self = static_cast<VtTerminal*>(userdata);
    if (!self || !term) return;
    GhosttyString title{};
    if (ghostty_terminal_get(term, GHOSTTY_TERMINAL_DATA_TITLE, &title) == GHOSTTY_SUCCESS) {
        self->m_title = (title.ptr && title.len > 0)
            ? QString::fromUtf8(reinterpret_cast<const char*>(title.ptr), static_cast<qsizetype>(title.len))
            : QString();
        if (self->m_titleCb) {
            self->m_titleCb(self->m_title);
        }
    }
}

void VtTerminal::feed(const QByteArray& data) {
    feed(data.constData(), static_cast<size_t>(data.size()));
}

void VtTerminal::feed(const char* data, size_t len) {
    if (!m_term || !data || len == 0) return;
    ghostty_terminal_vt_write(m_term, reinterpret_cast<const uint8_t*>(data), len);
}

void VtTerminal::reset() {
    if (!m_term) return;
    ghostty_terminal_reset(m_term);
    m_title.clear();
}

void VtTerminal::resize(uint16_t cols, uint16_t rows, uint32_t cellW, uint32_t cellH) {
    if (!m_term) return;
    cols = std::max<uint16_t>(cols, 1);
    rows = std::max<uint16_t>(rows, 1);
    cellW = std::max<uint32_t>(cellW, 1);
    cellH = std::max<uint32_t>(cellH, 1);
    ghostty_terminal_resize(m_term, cols, rows, cellW, cellH);
}

uint16_t VtTerminal::cols() const {
    uint16_t c = 0;
    if (m_term) ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_COLS, &c);
    return c;
}

uint16_t VtTerminal::rows() const {
    uint16_t r = 0;
    if (m_term) ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_ROWS, &r);
    return r;
}

bool VtTerminal::isAlternateScreen() const {
    GhosttyTerminalScreen screen = GHOSTTY_TERMINAL_SCREEN_PRIMARY;
    if (m_term) ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_ACTIVE_SCREEN, &screen);
    return screen == GHOSTTY_TERMINAL_SCREEN_ALTERNATE;
}

bool VtTerminal::isBracketedPasteEnabled() const {
    if (!m_term) return false;
    GhosttyTerminalModeConfig cfg{};
    cfg.mode = GHOSTTY_MODE_BRACKETED_PASTE;
    if (ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_MODE, &cfg) == GHOSTTY_SUCCESS) {
        return cfg.value;
    }
    return false;
}

void VtTerminal::applyTheme(const QColor& bg,
                            const QColor& fg,
                            const QColor& cursor,
                            const std::array<QColor, 16>& ansi16) {
    if (!m_term) return;
    const GhosttyColorRgb gBg = toGhosttyRgb(bg);
    const GhosttyColorRgb gFg = toGhosttyRgb(fg);
    const GhosttyColorRgb gCur = toGhosttyRgb(cursor);
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_COLOR_BACKGROUND, &gBg);
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_COLOR_FOREGROUND, &gFg);
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_COLOR_CURSOR, &gCur);

    GhosttyColorRgb palette[256];
    build256Palette(ansi16, palette);
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_COLOR_PALETTE, palette);
}

void VtTerminal::scrollDelta(intptr_t lines) {
    if (!m_term || lines == 0) return;
    GhosttyTerminalScrollViewport sv{};
    sv.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_DELTA;
    sv.value.delta = lines;
    ghostty_terminal_scroll_viewport(m_term, sv);
}

void VtTerminal::scrollToBottom() {
    if (!m_term) return;
    GhosttyTerminalScrollViewport sv{};
    sv.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_BOTTOM;
    ghostty_terminal_scroll_viewport(m_term, sv);
}

GhosttyTerminalScrollbar VtTerminal::scrollbar() const {
    GhosttyTerminalScrollbar sb{};
    if (m_term) ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_SCROLLBAR, &sb);
    return sb;
}

void VtTerminal::setViewportSelection(uint16_t startX, uint32_t startY, uint16_t endX, uint32_t endY) {
    if (!m_term) return;
    const uint16_t c = cols();
    const uint16_t r = rows();
    if (c == 0 || r == 0) return;

    startX = std::min<uint16_t>(startX, static_cast<uint16_t>(c - 1));
    endX = std::min<uint16_t>(endX, static_cast<uint16_t>(c - 1));
    startY = std::min<uint32_t>(startY, static_cast<uint32_t>(r - 1));
    endY = std::min<uint32_t>(endY, static_cast<uint32_t>(r - 1));

    if (startY > endY || (startY == endY && startX > endX)) {
        std::swap(startX, endX);
        std::swap(startY, endY);
    }

    GhosttyPoint pStart{};
    pStart.tag = GHOSTTY_POINT_TAG_VIEWPORT;
    pStart.value.coordinate = GhosttyPointCoordinate{startX, startY};

    GhosttyPoint pEnd{};
    pEnd.tag = GHOSTTY_POINT_TAG_VIEWPORT;
    pEnd.value.coordinate = GhosttyPointCoordinate{endX, endY};

    GhosttySelection sel{};
    if (ghostty_terminal_grid_ref(m_term, pStart, &sel.start) != GHOSTTY_SUCCESS) return;
    if (ghostty_terminal_grid_ref(m_term, pEnd, &sel.end) != GHOSTTY_SUCCESS) return;
    sel.rectangle = false;
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_SELECTION, &sel);
}

void VtTerminal::clearSelection() {
    if (!m_term) return;
    ghostty_terminal_set(m_term, GHOSTTY_TERMINAL_OPT_SELECTION, nullptr);
}

QString VtTerminal::selectedText() const {
    if (!m_term) return {};
    GhosttySelection sel{};
    if (ghostty_terminal_get(m_term, GHOSTTY_TERMINAL_DATA_SELECTION, &sel) != GHOSTTY_SUCCESS) {
        return {};
    }
    GhosttyFormatter fmt = nullptr;
    if (ghostty_formatter_terminal_new(nullptr, &fmt, m_term) != GHOSTTY_SUCCESS || !fmt) {
        return {};
    }
    const bool yes = true;
    ghostty_formatter_set(fmt, GHOSTTY_FORMATTER_OPT_UNWRAP, &yes);
    ghostty_formatter_set(fmt, GHOSTTY_FORMATTER_OPT_TRIM, &yes);
    ghostty_formatter_set(fmt, GHOSTTY_FORMATTER_OPT_SELECTION, &sel);

    uint8_t* ptr = nullptr;
    size_t len = 0;
    QString out;
    if (ghostty_formatter_format_alloc(fmt, nullptr, &ptr, &len) == GHOSTTY_SUCCESS && ptr && len > 0) {
        out = QString::fromUtf8(reinterpret_cast<const char*>(ptr), static_cast<qsizetype>(len));
    }
    ghostty_free(nullptr, ptr, len);
    ghostty_formatter_free(fmt);
    return out;
}

QString VtTerminal::plainText() const {
    if (!m_term) return {};
    GhosttyFormatter fmt = nullptr;
    if (ghostty_formatter_terminal_new(nullptr, &fmt, m_term) != GHOSTTY_SUCCESS || !fmt) {
        return {};
    }
    const bool yes = true;
    ghostty_formatter_set(fmt, GHOSTTY_FORMATTER_OPT_TRIM, &yes);

    uint8_t* ptr = nullptr;
    size_t len = 0;
    QString out;
    if (ghostty_formatter_format_alloc(fmt, nullptr, &ptr, &len) == GHOSTTY_SUCCESS && ptr && len > 0) {
        out = QString::fromUtf8(reinterpret_cast<const char*>(ptr), static_cast<qsizetype>(len));
    }
    ghostty_free(nullptr, ptr, len);
    ghostty_formatter_free(fmt);
    return out;
}

GhosttyMods VtTerminal::qtModsToGhosttyMods(Qt::KeyboardModifiers mods) {
    GhosttyMods out = 0;
    if (mods & Qt::ShiftModifier) out |= GHOSTTY_MODS_SHIFT;
    if (mods & Qt::ControlModifier) out |= GHOSTTY_MODS_CTRL;
    if (mods & Qt::AltModifier) out |= GHOSTTY_MODS_ALT;
    if (mods & Qt::MetaModifier) out |= GHOSTTY_MODS_SUPER;
    return out;
}

GhosttyKey VtTerminal::qtKeyToGhosttyKey(int qtKey, bool keypad) {
    if (qtKey >= Qt::Key_A && qtKey <= Qt::Key_Z) {
        return static_cast<GhosttyKey>(GHOSTTY_KEY_A + (qtKey - Qt::Key_A));
    }
    if (qtKey >= Qt::Key_0 && qtKey <= Qt::Key_9) {
        return keypad
            ? static_cast<GhosttyKey>(GHOSTTY_KEY_NUMPAD_0 + (qtKey - Qt::Key_0))
            : static_cast<GhosttyKey>(GHOSTTY_KEY_DIGIT_0 + (qtKey - Qt::Key_0));
    }
    if (qtKey >= Qt::Key_F1 && qtKey <= Qt::Key_F24) {
        return static_cast<GhosttyKey>(GHOSTTY_KEY_F1 + (qtKey - Qt::Key_F1));
    }
    switch (qtKey) {
    case Qt::Key_Return: return GHOSTTY_KEY_ENTER;
    case Qt::Key_Enter: return GHOSTTY_KEY_NUMPAD_ENTER;
    case Qt::Key_Backspace: return GHOSTTY_KEY_BACKSPACE;
    case Qt::Key_Tab:
    case Qt::Key_Backtab: return GHOSTTY_KEY_TAB;
    case Qt::Key_Escape: return GHOSTTY_KEY_ESCAPE;
    case Qt::Key_Space: return GHOSTTY_KEY_SPACE;
    case Qt::Key_Delete: return GHOSTTY_KEY_DELETE;
    case Qt::Key_Insert: return GHOSTTY_KEY_INSERT;
    case Qt::Key_Home: return GHOSTTY_KEY_HOME;
    case Qt::Key_End: return GHOSTTY_KEY_END;
    case Qt::Key_PageUp: return GHOSTTY_KEY_PAGE_UP;
    case Qt::Key_PageDown: return GHOSTTY_KEY_PAGE_DOWN;
    case Qt::Key_Left: return GHOSTTY_KEY_ARROW_LEFT;
    case Qt::Key_Right: return GHOSTTY_KEY_ARROW_RIGHT;
    case Qt::Key_Up: return GHOSTTY_KEY_ARROW_UP;
    case Qt::Key_Down: return GHOSTTY_KEY_ARROW_DOWN;
    case Qt::Key_Minus:
    case Qt::Key_Underscore: return GHOSTTY_KEY_MINUS;
    case Qt::Key_Equal:
    case Qt::Key_Plus: return GHOSTTY_KEY_EQUAL;
    case Qt::Key_BracketLeft:
    case Qt::Key_BraceLeft: return GHOSTTY_KEY_BRACKET_LEFT;
    case Qt::Key_BracketRight:
    case Qt::Key_BraceRight: return GHOSTTY_KEY_BRACKET_RIGHT;
    case Qt::Key_Backslash:
    case Qt::Key_Bar: return GHOSTTY_KEY_BACKSLASH;
    case Qt::Key_Semicolon:
    case Qt::Key_Colon: return GHOSTTY_KEY_SEMICOLON;
    case Qt::Key_Apostrophe:
    case Qt::Key_QuoteDbl: return GHOSTTY_KEY_QUOTE;
    case Qt::Key_QuoteLeft:
    case Qt::Key_AsciiTilde: return GHOSTTY_KEY_BACKQUOTE;
    case Qt::Key_Comma:
    case Qt::Key_Less: return GHOSTTY_KEY_COMMA;
    case Qt::Key_Period:
    case Qt::Key_Greater: return GHOSTTY_KEY_PERIOD;
    case Qt::Key_Slash:
    case Qt::Key_Question: return GHOSTTY_KEY_SLASH;
    default: return GHOSTTY_KEY_UNIDENTIFIED;
    }
}

QByteArray VtTerminal::encodeKey(const QKeyEvent* ev) {
    if (!m_term || !m_keyEncoder || !m_keyEvent || !ev) return {};

    // Pure modifier presses don't emit anything
    switch (ev->key()) {
    case Qt::Key_Shift:
    case Qt::Key_Control:
    case Qt::Key_Alt:
    case Qt::Key_AltGr:
    case Qt::Key_Meta:
    case Qt::Key_CapsLock:
    case Qt::Key_NumLock:
    case Qt::Key_ScrollLock:
        return {};
    default:
        break;
    }

    ghostty_key_encoder_set_from_terminal(m_keyEncoder, m_term);

    const bool keypad = (ev->modifiers() & Qt::KeypadModifier) != 0;
    const GhosttyKey gKey = qtKeyToGhosttyKey(ev->key(), keypad);
    GhosttyMods mods = qtModsToGhosttyMods(ev->modifiers());
    if (ev->key() == Qt::Key_Backtab) {
        mods |= GHOSTTY_MODS_SHIFT;
    }

    ghostty_key_event_set_action(m_keyEvent, ev->isAutoRepeat() ? GHOSTTY_KEY_ACTION_REPEAT : GHOSTTY_KEY_ACTION_PRESS);
    ghostty_key_event_set_key(m_keyEvent, gKey);
    ghostty_key_event_set_mods(m_keyEvent, mods);

    // Strip C0 control characters from Qt text so libghostty-vt derives Ctrl+key cleanly
    QByteArray utf8Bytes;
    const QString text = ev->text();
    if (!text.isEmpty()) {
        const char32_t cp = text.toUcs4().first();
        const bool isControl = (cp < 0x20 || cp == 0x7F);
        if (!isControl && !(mods & (GHOSTTY_MODS_CTRL | GHOSTTY_MODS_ALT))) {
            utf8Bytes = text.toUtf8();
        }
    }

    GhosttyMods consumedMods = 0;
    if (!utf8Bytes.isEmpty() && (mods & GHOSTTY_MODS_SHIFT)) {
        consumedMods |= GHOSTTY_MODS_SHIFT;
    }
    ghostty_key_event_set_consumed_mods(m_keyEvent, consumedMods);

    uint32_t unshiftedCp = 0;
    if (ev->key() >= Qt::Key_A && ev->key() <= Qt::Key_Z) {
        unshiftedCp = static_cast<uint32_t>('a' + (ev->key() - Qt::Key_A));
    } else if (ev->key() >= 0x20 && ev->key() <= 0x7E) {
        unshiftedCp = static_cast<uint32_t>(ev->key());
    }
    ghostty_key_event_set_unshifted_codepoint(m_keyEvent, unshiftedCp);

    GhosttyString gText{};
    if (!utf8Bytes.isEmpty()) {
        gText.ptr = reinterpret_cast<const uint8_t*>(utf8Bytes.constData());
        gText.len = static_cast<size_t>(utf8Bytes.size());
    }
    ghostty_key_event_set_utf8(m_keyEvent, gText);

    uint8_t buf[128];
    size_t written = 0;
    GhosttyResult res = ghostty_key_encoder_encode(m_keyEncoder, m_keyEvent, buf, sizeof(buf), &written);
    ghostty_key_event_set_utf8(m_keyEvent, GhosttyString{nullptr, 0});

    if (res == GHOSTTY_SUCCESS && written > 0) {
        return QByteArray(reinterpret_cast<const char*>(buf), static_cast<qsizetype>(written));
    }
    if (res == GHOSTTY_OUT_OF_SPACE && written > 0) {
        QByteArray dyn(static_cast<qsizetype>(written), Qt::Uninitialized);
        size_t written2 = 0;
        if (ghostty_key_encoder_encode(m_keyEncoder, m_keyEvent,
                                       reinterpret_cast<uint8_t*>(dyn.data()),
                                       static_cast<size_t>(dyn.size()),
                                       &written2) == GHOSTTY_SUCCESS) {
            dyn.truncate(static_cast<qsizetype>(written2));
            return dyn;
        }
    }

    // Fallback for any layout-specific printable UTF-8 character not mapped to a W3C physical key
    if (!utf8Bytes.isEmpty()) {
        return utf8Bytes;
    }
    return {};
}

QByteArray VtTerminal::encodePaste(const QString& text) const {
    if (text.isEmpty()) return {};
    QByteArray mutableInput = text.toUtf8();
    const bool bracketed = isBracketedPasteEnabled();

    size_t needed = 0;
    GhosttyResult res = ghostty_paste_encode(
        mutableInput.data(),
        static_cast<size_t>(mutableInput.size()),
        bracketed,
        nullptr,
        0,
        &needed);

    if (res == GHOSTTY_SUCCESS && needed == 0) {
        return {};
    }
    if (res != GHOSTTY_OUT_OF_SPACE && res != GHOSTTY_SUCCESS) {
        return {};
    }

    QByteArray out(static_cast<qsizetype>(needed), Qt::Uninitialized);
    size_t written = 0;
    res = ghostty_paste_encode(
        mutableInput.data(),
        static_cast<size_t>(mutableInput.size()),
        bracketed,
        reinterpret_cast<uint8_t*>(out.data()),
        static_cast<size_t>(out.size()),
        &written);
    if (res != GHOSTTY_SUCCESS) {
        return {};
    }
    out.truncate(static_cast<qsizetype>(written));
    return out;
}

bool VtTerminal::updateRenderState() {
    if (!m_term || !m_renderState) return false;
    return ghostty_render_state_update(m_renderState, m_term) == GHOSTTY_SUCCESS;
}

void VtTerminal::cleanRenderState() {
    if (m_renderState) {
        ghostty_render_state_clean(m_renderState);
    }
}

} // namespace omamox
