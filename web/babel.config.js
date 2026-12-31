// msw 3's @mswjs/interceptors chunk uses `import.meta.url` to locate its
// llhttp WASM asset. Babel cannot rewrite import.meta by itself (no
// @babel/plugin-transform-import-meta in this registry), so rewrite the only
// form used — `import.meta.url` — to its CJS equivalent: the module's own
// file URL. Semantically identical for `new URL(relative, import.meta.url)`.
const importMetaUrlShim = () => ({
  name: "transform-import-meta-url-shim",
  visitor: {
    MetaProperty(path) {
      const parent = path.parentPath;
      const node = parent && parent.node;
      if (
        node &&
        node.type === "MemberExpression" &&
        !node.computed &&
        node.property.type === "Identifier" &&
        node.property.name === "url"
      ) {
        parent.replaceWithSourceString(
          'require("url").pathToFileURL(__filename).href'
        );
      }
    },
  },
});

module.exports = {
  presets: [
    "@babel/preset-env",
    ["@babel/preset-react", { runtime: "automatic" }],
    "@babel/preset-typescript",
  ],
  plugins: [
    ["@babel/plugin-transform-class-properties", { loose: true }],
    ["@babel/plugin-transform-optional-chaining", { loose: true }],
    ["@babel/plugin-transform-private-methods", { loose: true }],
    "@babel/plugin-transform-class-static-block",
    importMetaUrlShim,
  ],
};
