import {
  composerEnterAction,
  getShortcut,
  insertTextareaNewline,
} from "@multica/core/shortcuts";

/**
 * Shared Enter handling for plain textareas that send messages.
 * Plain Enter sends. Shift+Enter keeps the native newline. Ctrl/Cmd+Enter
 * inserts a newline instead of submitting the surrounding form.
 */
export function handleComposerTextareaKeyDown(
  event: React.KeyboardEvent<HTMLTextAreaElement>,
  options: {
    value: string;
    onChange: (value: string) => void;
    onSend: () => void;
  },
): void {
  const action = composerEnterAction(event.nativeEvent, getShortcut("send"));
  if (action === "send") {
    event.preventDefault();
    options.onSend();
    return;
  }
  if (action !== "newline" || event.shiftKey) return;
  if (!event.metaKey && !event.ctrlKey) return;
  event.preventDefault();
  const el = event.currentTarget;
  const next = insertTextareaNewline(options.value, el.selectionStart, el.selectionEnd);
  options.onChange(next.value);
  requestAnimationFrame(() => {
    el.setSelectionRange(next.caret, next.caret);
  });
}
