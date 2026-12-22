import adapter from "@sveltejs/adapter-static";
export default {
  kit: {
    adapter: adapter({ fallback: "index.html" }),
    paths: { base: "/ui/next", relative: false },
    version: { name: "review" },
  },
};
