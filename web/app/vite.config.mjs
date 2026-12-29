import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";

// The SPA bundle. Vite, for one thing esbuild cannot do: keep each page's
// translations with the page. Paraglide compiles one module per message, and
// esbuild files every one of them in a single shared chunk that each page
// loads whole.
//
// The entry and the stylesheet keep fixed names, the ones index.html links
// and the server stamps with `?v=<hash>`. Everything else is a chunk named
// after its content, which the server caches for good (staticFiles in
// internal/server/web/static.go keys on the chunks/ folder).
export default defineConfig({
	root: import.meta.dirname,
	// Where the server serves outDir from: chunks load each other by this path.
	base: "/static/dist/",
	publicDir: false,
	plugins: [
		svelte({
			configFile: false,
			// Third-party components warn about their own markup.
			onwarn: (warning, handler) => {
				if (!warning.filename?.includes("node_modules")) handler(warning);
			},
		}),
	],
	// @lib and @components, from tsconfig.json.
	resolve: { tsconfigPaths: true },
	// The server gives this folder a policy of its own (workersDir in
	// internal/server/web/static.go). One file each: that policy refuses the
	// import of a chunk.
	worker: {
		format: "iife",
		rollupOptions: { output: { entryFileNames: "workers/[name]-[hash].js" } },
	},
	build: {
		outDir: "../static/dist",
		// The folder is embedded whole, so a chunk left by an earlier build
		// would ship in the binary.
		emptyOutDir: true,
		cssCodeSplit: false,
		rollupOptions: {
			input: "main.ts",
			output: {
				entryFileNames: "spa.min.js",
				chunkFileNames: "chunks/[name]-[hash].js",
				// A message is a module of a hundred bytes or so, and one that
				// two pages use becomes a chunk of its own: 165 requests to
				// show /login. Below 8 KB a shared chunk is copied into the
				// chunks that use it instead, which leaves 30 for the same
				// bytes on the wire. The option is experimental in Rolldown:
				// a release that renames it fails this build, and
				// `groups` (no copy, about 100 requests) is the fallback.
				codeSplitting: { experimentalInlineCommonChunks: { maxSize: 8192 } },
				assetFileNames: (asset) =>
					asset.names.some((name) => name.endsWith(".css"))
						? "spa.min.css"
						: "chunks/[name]-[hash][extname]",
			},
		},
	},
});
