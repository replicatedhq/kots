// Ambient module declarations for non-JS assets imported for side effects.
// Required by the TypeScript 7 checker, which validates side-effect imports
// that TS 5.x silently ignored.
declare module "*.scss";
declare module "*.css";

// react-vis ships its stylesheet without an extension in this import path.
declare module "*react-vis/dist/style";
