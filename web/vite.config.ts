import { defineConfig } from "vite";
import { sveltekit } from "@sveltejs/kit/vite";
import tailwind from "@tailwindcss/vite";
// Kit injects an inline style on its live region. Keep the region and
// apply Tailwind's equivalent external rule under the server's CSP.
export default defineConfig({
  plugins: [
    {
      name: "external-announcer-style",
      enforce: "pre",
      transform(source, id) {
        if (id.endsWith("/.svelte-kit/generated/root.svelte"))
          return source.replace(
            /(<div id="svelte-announcer"[^>]*?) style="[^"]+"/,
            '$1 class="sr-only"',
          );
      },
    },
    tailwind(),
    sveltekit(),
  ],
});
