// Best-effort crash + error telemetry. Every native-touching action
// wraps its call in `trace()`. Errors POST to /v1/crash with a stable
// label so we can correlate the user's report ("share crashed") with
// the actual stack server-side.
//
// Also installs a global JS error handler so uncaught errors don't
// silently disappear.

import { config } from './config';

type TraceCtx = Record<string, unknown>;

/** iOS puts the address of the file into its error texts, and a shared card is a
 *  file with the name of the person. */
const FILE_NAME = /[\w%-]+\.(vcf|png|jpe?g|heic|heif|webp|gif)\b/gi;
/** Files shared since the app was started, without the ending: iOS leaves it out in
 *  some texts, and those are in the language of the phone. */
const shared = new Set<string>();

/** From now on this name of a file stays out of every report. */
export function keepOut(fileName: string): void {
  const name = fileName.replace(/\.\w+$/, '');
  if (/[a-z0-9].*[a-z0-9]/i.test(name)) shared.add(name); // "_" alone names nobody and is in many texts
}

function withoutNames(text: string): string {
  const longestFirst = [...shared].sort((a, b) => b.length - a.length);
  return longestFirst.reduce((t, name) => t.split(name).join('<file>'), text.replace(FILE_NAME, '<file>.$1'));
}

export async function postCrash(payload: Record<string, unknown>): Promise<void> {
  try {
    await fetch(`${config.apiBase}/v1/crash`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ...payload, ts: new Date().toISOString() },
        (_, v) => (typeof v === 'string' ? withoutNames(v) : v)),
    });
  } catch { /* don't crash the crash logger */ }
}

/**
 * Runs `fn`. If it throws or rejects, POSTs the error + stack to
 * /v1/crash labelled with `where`, then re-throws so the caller's
 * own catch/Alert still fires.
 */
export async function trace<T>(where: string, ctx: TraceCtx, fn: () => Promise<T>): Promise<T> {
  await postCrash({ where, phase: 'start', ctx });
  try {
    const result = await fn();
    await postCrash({ where, phase: 'ok', ctx });
    return result;
  } catch (e) {
    await postCrash({
      where,
      phase: 'error',
      ctx,
      error: String(e),
      stack: (e as Error)?.stack,
      name: (e as Error)?.name,
    });
    throw e;
  }
}

// Global error handler was previously installed at module top-level here
// but caused v60 to crash on relaunch. Reverted to explicit per-call
// trace() only. Add back once we have proper RN-safe global handler.
