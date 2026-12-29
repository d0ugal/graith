import Foundation
import Testing
@testable import GraithTerminalCore

struct TerminalCoreTests {
    /// Writing a VT transcript renders into the grid: the written text appears
    /// in the visible rows (exercises libghostty-vt parse + render state).
    @Test func writeRendersToGrid() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        term.write("braw bothy\r\n")
        _ = term.updateRenderState()
        let lines = term.getVisibleText()
        #expect(lines.contains { $0.contains("braw bothy") })
    }

    /// Resizing keeps the terminal usable and re-renders prior content.
    @Test func resizePreservesContent() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        term.write("canny glen\r\n")
        term.resize(cols: 100, rows: 40, cellWidth: 8, cellHeight: 16)
        _ = term.updateRenderState()
        let lines = term.getVisibleText()
        #expect(lines.contains { $0.contains("canny glen") })
    }

    /// Multi-codepoint graphemes and each text style survive the trip from the
    /// render state, and one style does not switch on another.
    @Test func cellsCarryGraphemesAndStyles() {
        let term = GhosttyTerminalState(cols: 10, rows: 2)
        term.write("e\u{301}\u{1b}[1mB\u{1b}[0;3mI\u{1b}[0;4mU\u{1b}[0;9mS\u{1b}[0mN")
        _ = term.updateRenderState()

        var first: [GhosttyTerminalState.CellInfo] = []
        term.iterateRows { row, _, cells in if row == 0 { first = cells } }
        #expect(first.count == 10)
        #expect(first[0].codepoints == [0x65, 0x301])
        let styles = first[1...5].map { [$0.bold, $0.italic, $0.underline, $0.strikethrough] }
        #expect(styles == [
            [true, false, false, false], [false, true, false, false],
            [false, false, true, false], [false, false, false, true],
            [false, false, false, false],
        ])
    }

    /// Key encoding produces the expected control bytes: Enter -> CR (0x0D).
    @Test func encodeEnterKey() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        let data = term.encodeKey(action: GHOSTTY_KEY_ACTION_PRESS, key: GHOSTTY_KEY_ENTER, mods: 0, text: nil)
        #expect(data == Data([0x0D]))
    }

    /// Ctrl+C encodes to ETX (0x03).
    @Test func encodeCtrlC() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        let mods = GhosttyMods(GHOSTTY_MODS_CTRL)
        let data = term.encodeKey(action: GHOSTTY_KEY_ACTION_PRESS, key: GHOSTTY_KEY_C, mods: mods, text: "c")
        #expect(data == Data([0x03]))
    }

    /// Printable text encodes to its UTF-8 bytes.
    @Test func encodePrintable() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        let data = term.encodeKey(action: GHOSTTY_KEY_ACTION_PRESS, key: GHOSTTY_KEY_A, mods: 0, text: "a")
        #expect(data == Data("a".utf8))
    }

    /// Multi-byte text reaches the encoder whole, and does not leak into the
    /// next event that has no text.
    @Test func encodeMultiByteTextThenNone() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        let text = term.encodeKey(action: GHOSTTY_KEY_ACTION_PRESS, key: GHOSTTY_KEY_A, mods: 0, text: "é")
        #expect(text == Data("é".utf8))
        let enter = term.encodeKey(action: GHOSTTY_KEY_ACTION_PRESS, key: GHOSTTY_KEY_ENTER, mods: 0, text: nil)
        #expect(enter == Data([0x0D]))
    }

    /// A click encodes as an SGR mouse report once the program asks for them.
    @Test func encodeSGRMousePress() {
        let term = GhosttyTerminalState(cols: 80, rows: 24)
        term.write("\u{1b}[?1000h\u{1b}[?1006h")
        term.setMouseEncoderSize(screenWidth: 640, screenHeight: 384, cellWidth: 8, cellHeight: 16)
        let data = term.encodeMouse(action: GHOSTTY_MOUSE_ACTION_PRESS, button: GHOSTTY_MOUSE_BUTTON_LEFT,
                                    mods: 0, x: 20, y: 20)
        #expect(data == Data("\u{1b}[<0;3;2M".utf8))
    }

    /// Copying returns only the selected text, joins wrapped rows, and returns
    /// nothing (never the whole screen) when there is no selection.
    @Test func selectedTextCopiesOnlyTheSelection() {
        let term = GhosttyTerminalState(cols: 10, rows: 5)
        term.initSelection()
        defer { term.freeSelection() }
        term.write("braw bothy canny glen\r\ndreich")
        #expect(term.getSelectedText() == nil)

        term.selectionPress(col: 5, row: 0, surfaceX: 40, surfaceY: 8, timeNs: 1)
        term.selectionDrag(col: 5, row: 1, surfaceX: 47, surfaceY: 24,
                           columns: 10, cellWidth: 8, screenHeight: 80)
        #expect(term.getSelectedText() == "bothy canny")

        term.clearSelection()
        #expect(term.getSelectedText() == nil)
    }

    /// The search state finds matches in supplied visible text.
    @MainActor
    @Test func searchFindsMatches() {
        let search = TerminalSearchState()
        search.getVisibleText = { ["the dreich haar", "over the loch", "a dreich day"] }
        search.query = "dreich"
        search.search()
        #expect(search.matchCount == 2)
        #expect(search.currentMatch == 1)
        search.findNext()
        #expect(search.currentMatch == 2)
        search.findNext() // wraps
        #expect(search.currentMatch == 1)
    }
}
