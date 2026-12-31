// @vitest-environment node
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { createShortcutChord } from "./definitions";
import { configureShortcutPlatform } from "./platform";
import { composerEnterAction, insertTextareaNewline } from "./composer-enter";

function event(
  modifiers: Partial<{
    metaKey: boolean;
    ctrlKey: boolean;
    altKey: boolean;
    shiftKey: boolean;
    repeat: boolean;
    isComposing: boolean;
  }> = {},
): KeyboardEvent {
  return {
    key: "Enter",
    metaKey: false,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    repeat: false,
    isComposing: false,
    ...modifiers,
  } as KeyboardEvent;
}

describe("composerEnterAction", () => {
  const sendEnter = createShortcutChord("Enter");
  const sendModEnter = createShortcutChord("Enter", { primary: true });

  beforeEach(() => {
    configureShortcutPlatform("windows");
  });

  afterEach(() => {
    configureShortcutPlatform(null);
  });

  it("sends on plain Enter and newlines on modified Enter", () => {
    expect(composerEnterAction(event(), sendEnter)).toBe("send");
    expect(composerEnterAction(event({ shiftKey: true }), sendEnter)).toBe("newline");
    expect(composerEnterAction(event({ ctrlKey: true }), sendEnter)).toBe("newline");
    expect(composerEnterAction(event({ metaKey: true }), sendEnter)).toBe("newline");
  });

  it("keeps Mod+Enter as send when the user remaps it", () => {
    expect(composerEnterAction(event({ ctrlKey: true }), sendModEnter)).toBe("send");
    expect(composerEnterAction(event(), sendModEnter)).toBe("none");
  });

  it("does not send while composing or repeating", () => {
    expect(composerEnterAction(event({ isComposing: true }), sendEnter)).toBe("none");
    expect(composerEnterAction(event({ repeat: true }), sendEnter)).toBe("none");
  });
});

describe("insertTextareaNewline", () => {
  it("inserts a newline at the caret", () => {
    expect(insertTextareaNewline("abcd", 2, 2)).toEqual({
      value: "ab\ncd",
      caret: 3,
    });
  });
});
