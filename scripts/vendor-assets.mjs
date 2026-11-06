import { copyFile, mkdir } from "node:fs/promises";

await mkdir(new URL("../assets/vendor/", import.meta.url), { recursive: true });
await copyFile(
  new URL("../node_modules/htmx.org/dist/htmx.min.js", import.meta.url),
  new URL("../assets/vendor/htmx.min.js", import.meta.url),
);
