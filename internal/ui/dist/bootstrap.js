
				{
					__sveltekit_x9u2nz = {
						base: "/ui/next",
						assets: "/ui/next"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/next/_app/immutable/entry/start.5CxYrPpF.js"),
						import("/ui/next/_app/immutable/entry/app.BCT22jyO.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			