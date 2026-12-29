// Reads audio tags with the server's own TagLib: taglib.wasm is the module
// go.senan.xyz/taglib embeds, driven through the WASI calls that library backs
// with a read-only folder, here backed by the one File being read.
//
// Everything this file needs is in it or in its message: the server sends it
// under a policy that compiles WebAssembly and allows nothing else, no fetch
// and no import (workerCSP in internal/server/web/static.go).

export type TagRequest = { module: ArrayBuffer; files: { path: string; file: File }[]; keys: string[] };
export type RawTags = Record<string, string[]>;

type Exports = {
	memory: WebAssembly.Memory;
	_initialize(): void;
	malloc(size: number): number;
	taglib_file_tags(name: number): number;
};
declare const FileReaderSync: new () => { readAsArrayBuffer(blob: Blob): ArrayBuffer };

const OK = 0;
const EBADF = 8;
const EINVAL = 28;
const EROFS = 69;
const ROOT_FD = 3;
const FILE_FD = 4;
const RIGHT_FD_WRITE = 1n << 6n;
const READ_RIGHTS = 0xffffffffffffffffn & ~RIGHT_FD_WRITE;
const DIRECTORY = 3;
const REGULAR_FILE = 4;
const BLOCK = 64 * 1024;

const decoder = new TextDecoder();
const encoder = new TextEncoder();
const reader = new FileReaderSync();

// TagLib reads a few bytes at a time, and each read of a File is a round trip.
function blockReader(file: File) {
	let start = -1;
	let block = new Uint8Array();
	return (pos: number, max: number) => {
		const at = Math.floor(pos / BLOCK) * BLOCK;
		if (at !== start) {
			block = new Uint8Array(reader.readAsArrayBuffer(file.slice(at, at + BLOCK)));
			start = at;
		}
		return block.subarray(pos - at, pos - at + max);
	};
}

function readFile(module: WebAssembly.Module, file: File): RawTags {
	const read = blockReader(file);
	let pos = 0;
	const refuse = () => EROFS;
	const abort = () => {
		throw new Error("TagLib aborted");
	};
	const wasi = {
		fd_close: () => OK,
		fd_fdstat_set_flags: () => OK,
		fd_filestat_set_size: refuse,
		fd_write: refuse,
		proc_exit: abort,
		fd_fdstat_get(fd: number, out: number) {
			const v = view();
			v.setUint8(out, fd === ROOT_FD ? DIRECTORY : REGULAR_FILE);
			v.setUint16(out + 2, 0, true);
			v.setBigUint64(out + 8, READ_RIGHTS, true);
			v.setBigUint64(out + 16, READ_RIGHTS, true);
			return OK;
		},
		fd_prestat_get(fd: number, out: number) {
			if (fd !== ROOT_FD) return EBADF;
			view().setUint32(out, 0, true);
			view().setUint32(out + 4, 1, true);
			return OK;
		},
		fd_prestat_dir_name(_fd: number, out: number) {
			bytes()[out] = "/".charCodeAt(0);
			return OK;
		},
		// TagLib tries to open for writing first, and falls back.
		path_open(...args: [number, number, number, number, number, bigint, bigint, number, number]) {
			const [, , , , , rights, , , out] = args;
			if (rights & RIGHT_FD_WRITE) return EROFS;
			pos = 0;
			view().setUint32(out, FILE_FD, true);
			return OK;
		},
		fd_seek(_fd: number, offset: bigint, whence: number, out: number) {
			const from = whence === 0 ? 0 : whence === 1 ? pos : file.size;
			const next = from + Number(offset);
			if (next < 0) return EINVAL;
			pos = next;
			view().setBigUint64(out, BigInt(next), true);
			return OK;
		},
		fd_read(_fd: number, vectors: number, count: number, out: number) {
			const v = view();
			const mem = bytes();
			let total = 0;
			for (let i = 0; i < count; i++) {
				let to = v.getUint32(vectors + i * 8, true);
				let left = v.getUint32(vectors + i * 8 + 4, true);
				while (left > 0 && pos < file.size) {
					const chunk = read(pos, left);
					if (chunk.length === 0) break;
					mem.set(chunk, to);
					to += chunk.length;
					left -= chunk.length;
					pos += chunk.length;
					total += chunk.length;
				}
			}
			v.setUint32(out, total, true);
			return OK;
		},
	};
	const instance = new WebAssembly.Instance(module, {
		wasi_snapshot_preview1: wasi,
		env: { __cxa_allocate_exception: abort, __cxa_throw: abort },
	});
	const wasm = instance.exports as unknown as Exports;
	// Made anew at each use: the memory's buffer is replaced when it grows.
	const view = () => new DataView(wasm.memory.buffer);
	const bytes = () => new Uint8Array(wasm.memory.buffer);
	wasm._initialize();

	const name = encoder.encode(`/${file.name}\0`);
	const nameAt = wasm.malloc(name.length);
	bytes().set(name, nameAt);
	const tags: RawTags = {};
	// A null-terminated array of "KEY\tvalue" strings, or null for a file
	// TagLib does not know.
	let row = wasm.taglib_file_tags(nameAt);
	if (row === 0) return tags;
	const mem = bytes();
	for (const v = view(); ; row += 4) {
		const at = v.getUint32(row, true);
		if (at === 0) return tags;
		const text = decoder.decode(mem.subarray(at, mem.indexOf(0, at)));
		const tab = text.indexOf("\t");
		const key = text.slice(0, tab);
		tags[key] = [...(tags[key] ?? []), text.slice(tab + 1)];
	}
}

// A file TagLib cannot parse has no tags, as on the server.
function tagsOf(module: WebAssembly.Module, file: File): RawTags {
	try {
		return readFile(module, file);
	} catch {
		return {};
	}
}

self.onmessage = async ({ data }: MessageEvent<TagRequest>) => {
	const module = await WebAssembly.compile(data.module);
	const out = new Map<string, RawTags>();
	for (const { path, file } of data.files) {
		const tags = Object.entries(tagsOf(module, file));
		out.set(path, Object.fromEntries(tags.filter(([key]) => data.keys.includes(key))));
	}
	self.postMessage(out);
};

// Thrown again, a rejection (WebAssembly refused) reaches the page as an error.
self.onunhandledrejection = (e) => {
	throw e.reason;
};
