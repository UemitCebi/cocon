
				{
					__sveltekit_x9u2nz = {
						base: "/ui",
						assets: "/ui"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/_app/immutable/entry/start.poa_gRZ8.js"),
						import("/ui/_app/immutable/entry/app.D-lu5t0o.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			