import { defineConfig } from "vite";
import { sveltekit } from "@sveltejs/kit/vite";
import adapter from "@sveltejs/adapter-static";
import tailwind from "@tailwindcss/vite";
// Kit injects an inline style on its live region. Keep the region and
// apply Tailwind's equivalent external rule under the server's CSP.
export default defineConfig({
  plugins: [
    {
      name: "external-announcer-style",
      enforce: "pre",
      transform(source, id) {
        if (!id.endsWith("/@sveltejs/kit/src/runtime/components/root.svelte"))
          return;
        const external = source.replace(
          /(<div\s+id="svelte-announcer"[^>]*?)\s+style="[^"]+"/,
          '$1 class="sr-only"',
        );
        if (external === source) this.error("Unexpected Kit announcer markup");
        return { code: external, map: null };
      },
    },
    tailwind(),
    sveltekit({
      adapter: adapter({ fallback: "index.html" }),
      paths: { base: "/ui", relative: false },
      version: { name: "review" },
    }),
  ],
});
