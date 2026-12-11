import { python } from "@codemirror/lang-python";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { setDiagnostics } from "@codemirror/lint";
import { Compartment, RangeSet, StateEffect, StateField } from "@codemirror/state";
import { Decoration, EditorView, GutterMarker, gutter, gutterLineClass, type DecorationSet } from "@codemirror/view";
import { tags } from "@lezer/highlight";
import { basicSetup } from "codemirror";
import { useEffect, useRef } from "react";
import type { Problem } from "./api";

class ErrorDotMarker extends GutterMarker {
  override eq(other: GutterMarker) {
    return other instanceof ErrorDotMarker;
  }
  override toDOM() {
    const marker = document.createElement("span");
    marker.textContent = "●";
    marker.setAttribute("aria-hidden", "true");
    return marker;
  }
}

class ErrorLineGutterClass extends GutterMarker {
  override elementClass = "cm-errorLineGutter";
  override eq(other: GutterMarker) {
    return other instanceof ErrorLineGutterClass;
  }
}

const errorDotMarker = new ErrorDotMarker();
const errorLineGutterClass = new ErrorLineGutterClass();
const errorLineDecoration = Decoration.line({ class: "cm-errorLine" });
const setErrorLineEffect = StateEffect.define<number | null>();

interface ErrorHighlightState {
  pos: number | null;
  decorations: DecorationSet;
  dotMarkers: RangeSet<GutterMarker>;
  gutterClasses: RangeSet<GutterMarker>;
}

const emptyErrorHighlight: ErrorHighlightState = {
  pos: null,
  decorations: Decoration.none,
  dotMarkers: RangeSet.empty,
  gutterClasses: RangeSet.empty,
};

function buildErrorHighlightAt(lineFrom: number): ErrorHighlightState {
  return {
    pos: lineFrom,
    decorations: Decoration.set([errorLineDecoration.range(lineFrom)]),
    dotMarkers: RangeSet.of([errorDotMarker.range(lineFrom)]),
    gutterClasses: RangeSet.of([errorLineGutterClass.range(lineFrom)]),
  };
}

const errorHighlightField = StateField.define<ErrorHighlightState>({
  create: () => emptyErrorHighlight,
  update(state, tr) {
    for (const effect of tr.effects) {
      if (effect.is(setErrorLineEffect)) {
        const lineNo = effect.value;
        if (lineNo == null || lineNo < 1 || lineNo > tr.state.doc.lines) {
          return emptyErrorHighlight;
        }
        return buildErrorHighlightAt(tr.state.doc.line(lineNo).from);
      }
    }
    if (tr.docChanged && state.pos !== null) {
      if (tr.state.doc.length === 0) return emptyErrorHighlight;
      const mapped = tr.changes.mapPos(state.pos, 1);
      const clamped = Math.max(0, Math.min(mapped, tr.state.doc.length));
      const lineFrom = tr.state.doc.lineAt(clamped).from;
      return buildErrorHighlightAt(lineFrom);
    }
    return state;
  },
  provide: (field) => [
    EditorView.decorations.from(field, (s) => s.decorations),
    gutterLineClass.from(field, (s) => s.gutterClasses),
  ],
});

const errorMarkerGutter = gutter({
  class: "cm-error-gutter",
  markers: (editorView) => editorView.state.field(errorHighlightField).dotMarkers,
});

const theme = EditorView.theme({
  "&": {
    color: "var(--foreground)",
    backgroundColor: "var(--code-bg)",
  },
  ".cm-gutters": {
    backgroundColor: "var(--subtle)",
    color: "var(--muted-fg)",
    border: "0",
    borderRight: "1px solid var(--border)",
  },
  ".cm-activeLine": {
    backgroundColor: "var(--selected)",
  },
  ".cm-activeLineGutter": {
    backgroundColor: "var(--selected)",
    color: "var(--foreground)",
  },
  ".cm-line.cm-errorLine, .cm-activeLine.cm-errorLine": {
    backgroundColor: "var(--code-err-line)",
    boxShadow: "inset 3px 0 0 var(--danger-fg)",
  },
  ".cm-gutterElement.cm-errorLineGutter, .cm-activeLineGutter.cm-errorLineGutter": {
    backgroundColor: "var(--code-err-line)",
    color: "var(--danger-fg)",
    fontWeight: "600",
  },
  ".cm-error-gutter .cm-gutterElement": {
    padding: "0 3px 0 7px",
    color: "var(--danger-fg)",
    fontWeight: "700",
    fontSize: "11px",
  },
  ".cm-content": {
    caretColor: "var(--foreground)",
  },
  ".cm-cursor, .cm-dropCursor": {
    borderLeftColor: "var(--foreground)",
  },
  ".cm-selectionBackground, &.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground": {
    backgroundColor: "var(--selected)",
  },
});

const highlight = HighlightStyle.define([
  { tag: [tags.keyword, tags.bool, tags.null], color: "var(--primary)", fontWeight: "600" },
  { tag: [tags.string, tags.regexp, tags.character], color: "var(--danger-fg)" },
  { tag: [tags.number, tags.constant(tags.variableName)], color: "var(--warn-fg)" },
  { tag: tags.comment, color: "var(--muted-fg)", fontStyle: "italic" },
  { tag: tags.definition(tags.variableName), color: "var(--primary)" },
]);

function resolveProblemTarget(editor: EditorView, problem?: Problem): {
  lineNo: number;
  from: number;
  to: number;
} | null {
  const lineNo = problem?.line;
  if (!lineNo || lineNo < 1) return null;
  const doc = editor.state.doc;
  if (lineNo > doc.lines) return null;
  const line = doc.line(lineNo);
  const colIndex = Math.max((problem.column ?? 1) - 1, 0);
  const characters = Array.from(line.text).slice(0, colIndex);
  const from = Math.min(line.from + characters.join("").length, line.to);
  const to = Math.min(from + 1, line.to);
  return { lineNo, from, to };
}

export default function SourceEditor({ value, onChange, problem }: {
  value: string;
  onChange: (value: string) => void;
  problem?: Problem;
}) {
  const mountRef = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView>(null);
  const startValue = useRef(value);
  const listener = useRef(new Compartment());

  useEffect(() => {
    if (!mountRef.current) return;
    const editor = new EditorView({
      doc: startValue.current,
      parent: mountRef.current,
      extensions: [
        errorHighlightField,
        errorMarkerGutter,
        basicSetup,
        python(),
        theme,
        syntaxHighlighting(highlight),
        EditorView.lineWrapping,
        EditorView.contentAttributes.of({ "aria-label": "Starlark 源码", spellcheck: "false" }),
        listener.current.of([]),
      ],
    });
    view.current = editor;
    return () => {
      editor.destroy();
      view.current = null;
    };
  }, []);

  useEffect(() => {
    const editor = view.current;
    if (!editor) return;
    editor.dispatch({
      effects: listener.current.reconfigure(
        EditorView.updateListener.of((update) => {
          if (update.docChanged) onChange(update.state.doc.toString());
        }),
      ),
    });
  }, [onChange]);

  useEffect(() => {
    const editor = view.current;
    if (!editor || editor.state.doc.toString() === value) return;
    editor.dispatch({ changes: { from: 0, to: editor.state.doc.length, insert: value } });
  }, [value]);

  useEffect(() => {
    const editor = view.current;
    if (!editor) return;
    const target = resolveProblemTarget(editor, problem);
    if (!target || !problem) {
      editor.dispatch(setDiagnostics(editor.state, []));
      editor.dispatch({ effects: setErrorLineEffect.of(null) });
      return;
    }
    editor.dispatch(
      setDiagnostics(editor.state, [
        { from: target.from, to: target.to, severity: "error", message: problem.message },
      ]),
    );
    editor.dispatch({
      selection: { anchor: target.from },
      effects: [
        setErrorLineEffect.of(target.lineNo),
        EditorView.scrollIntoView(target.from, { y: "center" }),
      ],
    });
  }, [problem]);

  function jumpToProblemLine() {
    const editor = view.current;
    if (!editor || !problem?.line || problem.line < 1) return;
    const doc = editor.state.doc;
    if (doc.lines < 1) return;
    const safeLineNo = Math.min(problem.line, doc.lines);
    const line = doc.line(safeLineNo);
    const colIndex = Math.max((problem.column ?? 1) - 1, 0);
    const characters = Array.from(line.text).slice(0, colIndex);
    const from = Math.min(line.from + characters.join("").length, line.to);
    const effects: StateEffect<unknown>[] = [EditorView.scrollIntoView(from, { y: "center" })];
    if (problem.line <= doc.lines) {
      effects.push(setErrorLineEffect.of(problem.line));
    }
    editor.dispatch({ selection: { anchor: from }, effects });
    editor.focus();
  }

  const hasLineProblem = typeof problem?.line === "number" && problem.line >= 1;

  return (
    <div className="editor" style={hasLineProblem ? { borderColor: "var(--danger-border)" } : undefined}>
      {hasLineProblem && problem && (
        <div
          role="status"
          style={{
            backgroundColor: "var(--danger-bg)",
            color: "var(--danger-fg)",
            borderBottom: "1px solid var(--danger-border)",
          }}
          className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2 text-xs"
        >
          <div className="mono-num min-w-0 flex-1 leading-5 font-medium break-words">
            ✕ Starlark 语法校验未通过：第 {problem.line} 行，第 {problem.column ?? 1} 列 — {problem.message}
          </div>
          <button
            type="button"
            onClick={jumpToProblemLine}
            style={{
              color: "var(--danger-fg)",
              borderColor: "var(--danger-border)",
              backgroundColor: "var(--card)",
            }}
            className="mono-num shrink-0 rounded-[6px] border px-2.5 py-1 text-xs font-semibold transition-opacity hover:opacity-85"
          >
            定位到第 {problem.line} 行
          </button>
        </div>
      )}
      <div ref={mountRef} />
    </div>
  );
}
