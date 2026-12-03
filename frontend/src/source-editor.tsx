import { python } from "@codemirror/lang-python";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { setDiagnostics } from "@codemirror/lint";
import { Compartment } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { tags } from "@lezer/highlight";
import { basicSetup } from "codemirror";
import { useEffect, useRef } from "react";
import type { Problem } from "./api";

const theme = EditorView.theme({
  "&": { color: "var(--foreground)", backgroundColor: "var(--card)" },
  ".cm-gutters": { backgroundColor: "var(--muted)", color: "var(--muted-fg)", border: 0 },
  ".cm-activeLine, .cm-activeLineGutter": { backgroundColor: "var(--selected)" },
  ".cm-content": { caretColor: "var(--foreground)" },
  ".cm-cursor": { borderLeftColor: "var(--foreground)" },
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

export default function SourceEditor({ value, onChange, problem }: {
  value: string;
  onChange: (value: string) => void;
  problem?: Problem;
}) {
  const parent = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView>(null);
  const startValue = useRef(value);
  const listener = useRef(new Compartment());

  useEffect(() => {
    if (!parent.current) return;
    const editor = new EditorView({
      doc: startValue.current,
      parent: parent.current,
      extensions: [
        basicSetup, python(), theme, syntaxHighlighting(highlight), EditorView.lineWrapping,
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
    editor.dispatch({ effects: listener.current.reconfigure(EditorView.updateListener.of((update) => {
      if (update.docChanged) onChange(update.state.doc.toString());
    })) });
  }, [onChange]);

  useEffect(() => {
    const editor = view.current;
    if (!editor || editor.state.doc.toString() === value) return;
    editor.dispatch({ changes: { from: 0, to: editor.state.doc.length, insert: value } });
  }, [value]);

  useEffect(() => {
    const editor = view.current;
    if (!editor) return;
    const doc = editor.state.doc;
    if (!problem?.line || problem.line < 1 || problem.line > doc.lines) {
      editor.dispatch(setDiagnostics(editor.state, []));
      return;
    }
    const line = doc.line(problem.line);
    const characters = Array.from(line.text).slice(0, Math.max((problem.column ?? 1) - 1, 0));
    const from = line.from + characters.join("").length;
    editor.dispatch(setDiagnostics(editor.state, [{ from, to: Math.min(from + 1, line.to), severity: "error", message: problem.message }]));
    editor.dispatch({ selection: { anchor: from }, effects: EditorView.scrollIntoView(from, { y: "center" }) });
  }, [problem]);

  return <div ref={parent} className="editor" />;
}
