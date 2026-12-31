import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vitest/config';

// The build goes straight into the Go embed directory.
const out = '../internal/ui/web/dist/app';

export default defineConfig({
	plugins: [
		tailwindcss(),
		sveltekit({
			compilerOptions: {
				runes: ({ filename }) =>
					filename.split(/[/\\]/).includes('node_modules') ? undefined : true
			},
			adapter: adapter({ pages: out, assets: out, fallback: 'index.html', strict: false })
		})
	],
	server: {
		proxy: {
			'/api': process.env.KUR8IO_UI_API ?? 'http://127.0.0.1:8080',
			'/auth': process.env.KUR8IO_UI_API ?? 'http://127.0.0.1:8080'
		}
	},
	test: {
		include: ['src/**/*.test.ts']
	}
});
