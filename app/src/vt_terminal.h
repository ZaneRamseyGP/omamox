#pragma once

#include <QByteArray>
#include <QColor>
#include <QKeyEvent>
#include <QString>
#include <array>
#include <functional>
#include <ghostty/vt.h>

namespace omamox {

class VtTerminal {
public:
    using WritePtyCallback = std::function<void(const QByteArray&)>;
    using TitleCallback = std::function<void(const QString&)>;

    VtTerminal(uint16_t cols = 80, uint16_t rows = 24);
    ~VtTerminal();

    VtTerminal(const VtTerminal&) = delete;
    VtTerminal& operator=(const VtTerminal&) = delete;

    void setWritePtyCallback(WritePtyCallback cb) { m_writePtyCb = std::move(cb); }
    void setTitleCallback(TitleCallback cb) { m_titleCb = std::move(cb); }

    void feed(const QByteArray& data);
    void feed(const char* data, size_t len);
    void reset();
    void resize(uint16_t cols, uint16_t rows, uint32_t cellW = 8, uint32_t cellH = 16);

    uint16_t cols() const;
    uint16_t rows() const;
    bool isAlternateScreen() const;
    bool isBracketedPasteEnabled() const;
    QString title() const { return m_title; }

    void applyTheme(const QColor& bg,
                    const QColor& fg,
                    const QColor& cursor,
                    const std::array<QColor, 16>& ansi16);

    // Viewport scrolling & scrollbar info
    void scrollDelta(intptr_t lines);
    void scrollToBottom();
    GhosttyTerminalScrollbar scrollbar() const;

    // Selection (in viewport coordinates)
    void setViewportSelection(uint16_t startX, uint32_t startY, uint16_t endX, uint32_t endY);
    void clearSelection();
    QString selectedText() const;
    QString plainText() const;

    // Input encoding using libghostty-vt key encoder & paste encoder
    QByteArray encodeKey(const QKeyEvent* ev);
    QByteArray encodePaste(const QString& text) const;

    // Render state access
    bool updateRenderState();
    void cleanRenderState();
    GhosttyRenderState renderState() const { return m_renderState; }
    GhosttyRenderStateRowIterator rowIterator() const { return m_rowIter; }
    GhosttyRenderStateRowCells rowCells() const { return m_rowCells; }
    GhosttyTerminal handle() const { return m_term; }

private:
    static void onWritePty(GhosttyTerminal term, void* userdata, const uint8_t* data, size_t len);
    static void onTitleChanged(GhosttyTerminal term, void* userdata);
    static GhosttyKey qtKeyToGhosttyKey(int qtKey, bool keypad);
    static GhosttyMods qtModsToGhosttyMods(Qt::KeyboardModifiers mods);

    GhosttyTerminal m_term = nullptr;
    GhosttyRenderState m_renderState = nullptr;
    GhosttyRenderStateRowIterator m_rowIter = nullptr;
    GhosttyRenderStateRowCells m_rowCells = nullptr;
    GhosttyKeyEncoder m_keyEncoder = nullptr;
    GhosttyKeyEvent m_keyEvent = nullptr;

    WritePtyCallback m_writePtyCb;
    TitleCallback m_titleCb;
    QString m_title;
};

} // namespace omamox
