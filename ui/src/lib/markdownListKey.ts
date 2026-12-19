export function shouldContinueMarkdownList(event: {
  key: string;
  shiftKey: boolean;
  nativeEvent: Pick<KeyboardEvent, "isComposing" | "keyCode">;
}): boolean {
  const { key, shiftKey, nativeEvent } = event;
  // Safari can end composition before the confirming keydown, leaving keyCode 229 as the IME signal.
  return key === "Enter" && !shiftKey && !nativeEvent.isComposing && nativeEvent.keyCode !== 229;
}
