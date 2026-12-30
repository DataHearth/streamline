import taglibUrl from "./taglib.wasm?url";
import type { RawTags, TagRequest } from "./taglib.worker";
import TagWorker from "./taglib.worker?worker";
import type { UploadEntry } from "./upload";

export const AUDIO = /\.(flac|mp3|m4a|ogg|opus|wav)$/i;

// The tags the import places a file by, under TagLib's own names.
const KEYS = ["TITLE", "ALBUM", "TRACKNUMBER", "DISCNUMBER"];

// The tags of each audio file, by path, read by the TagLib the server imports
// with, so that the preview resolves files as the import will. null when this
// browser cannot run it: the preview then goes by the names alone.
export async function readTags(entries: UploadEntry[], signal: AbortSignal): Promise<Map<string, RawTags> | null> {
	const files = entries.filter((e) => AUDIO.test(e.path)).map(({ path, file }) => ({ path, file }));
	if (files.length === 0) return new Map();
	let worker: Worker | undefined;
	try {
		const res = await fetch(taglibUrl, { signal });
		if (!res.ok) return null;
		const module = await res.arrayBuffer();
		const w = new TagWorker();
		worker = w;
		return await new Promise<Map<string, RawTags>>((resolve, reject) => {
			signal.addEventListener("abort", () => reject(signal.reason), { once: true });
			w.onmessage = ({ data }: MessageEvent<Map<string, RawTags>>) => resolve(data);
			w.onerror = reject;
			w.postMessage({ module, files, keys: KEYS } satisfies TagRequest, [module]);
		});
	} catch {
		signal.throwIfAborted();
		return null;
	} finally {
		worker?.terminate();
	}
}
