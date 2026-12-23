
				{
					__sveltekit_x9u2nz = {
						base: "/ui",
						version: "review",
						assets: "/ui"
					};

					const element = document.currentScript.parentElement;

					import("/ui/_app/immutable/entry/start.Db97zo79.js").then(async (kit) => {
						kit.init(__sveltekit_x9u2nz);
						const app = await import("/ui/_app/immutable/entry/app.BqZHBqgm.js");
						kit.start(app, element);
					});
				}
			