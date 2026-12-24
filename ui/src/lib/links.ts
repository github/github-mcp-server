export function httpUrl(value: string): string | null {
  try {
    const url = new URL(value);
    return url.protocol === "https:" || url.protocol === "http:" ? url.href : null;
  } catch {
    return null;
  }
}

export async function openExternalLink(
  value: string,
  hostOpen: ((url: string) => Promise<{ isError?: boolean }>) | null,
  browserOpen: (url: string) => void,
): Promise<void> {
  const url = httpUrl(value);
  if (!url) throw new Error("Cannot open a non-HTTP(S) URL");

  if (!hostOpen) {
    browserOpen(url);
    return;
  }
  const result = await hostOpen(url);
  if (result.isError) throw new Error("Host declined to open the link");
}
