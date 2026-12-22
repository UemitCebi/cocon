
				{
					__sveltekit_x9u2nz = {
						base: "/ui/next",
						assets: "/ui/next"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/next/_app/immutable/entry/start.CI4Yqehg.js"),
						import("/ui/next/_app/immutable/entry/app.7C8iR4wB.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			