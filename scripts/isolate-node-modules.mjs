import { writeFile } from "node:fs/promises";

await writeFile(
  new URL("../node_modules/go.mod", import.meta.url),
  "module npm.local/dependencies\n\ngo 1.27.1\n",
);
