
				{
					__sveltekit_x9u2nz = {
						base: "/ui",
						assets: "/ui"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/_app/immutable/entry/start.ClnOA0xL.js"),
						import("/ui/_app/immutable/entry/app.V-rSLV1u.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			