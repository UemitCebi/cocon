
				{
					__sveltekit_x9u2nz = {
						base: "/ui/next",
						assets: "/ui/next"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/next/_app/immutable/entry/start.D_xoY2VI.js"),
						import("/ui/next/_app/immutable/entry/app.DjfFm2Ko.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			