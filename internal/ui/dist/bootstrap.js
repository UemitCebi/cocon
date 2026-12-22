
				{
					__sveltekit_x9u2nz = {
						base: "/ui/next",
						assets: "/ui/next"
					};

					const element = document.currentScript.parentElement;

					Promise.all([
						import("/ui/next/_app/immutable/entry/start.v-u7o6uZ.js"),
						import("/ui/next/_app/immutable/entry/app.BS-eYXvh.js")
					]).then(([kit, app]) => {
						kit.start(app, element);
					});
				}
			