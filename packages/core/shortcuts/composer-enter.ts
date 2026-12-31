import {
  createShortcutChord,
  isPlainShortcut,
  shortcutMatchesEvent,
  type ShortcutChord,
} from "./definitions";
import { isImeComposing } from "../utils";

/** Issue-create and other non-message submits keep the modifier chord. */
export const MOD_ENTER_SHORTCUT = createShortcutChord("Enter", { primary: true });

export type ComposerEnterAction = "send" | "newline" | "none";

function isEnterEvent(event: KeyboardEvent): boolean {
  return event.key === "Enter" && !event.repeat;
}

function hasNewlineModifier(event: KeyboardEvent): boolean {
  return event.shiftKey || event.metaKey || event.ctrlKey;
}

/**
 * Decide whether a composer Enter should send or insert a newline.
 *
 * Default send is plain Enter. Shift+Enter and Ctrl/Cmd+Enter then insert a
 * newline. If the user remaps send back to Mod+Enter, only that chord sends.
 */
export function composerEnterAction(
  event: KeyboardEvent,
  sendShortcut: ShortcutChord | null,
): ComposerEnterAction {
  if (!isEnterEvent(event) || event.altKey) return "none";
  if (isImeComposing(event)) return "none";
  if (shortcutMatchesEvent(sendShortcut, event)) return "send";
  if (isPlainShortcut(sendShortcut, "Enter") && hasNewlineModifier(event)) {
    return "newline";
  }
  return "none";
}

export function insertTextareaNewline(
  value: string,
  start: number,
  end: number,
): { value: string; caret: number } {
  return {
    value: `${value.slice(0, start)}\n${value.slice(end)}`,
    caret: start + 1,
  };
}
