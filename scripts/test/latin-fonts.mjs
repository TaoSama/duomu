// Draws Latin text with the same two files everywhere, whatever a computer has
// installed. Both names come first among the app's own fonts that Linux can have.
import { readFileSync } from "node:fs";

const LATIN_FONTS = [
  ["Inter", "../../web/fonts/InterVariable-latin.woff2"],
  ["JetBrains Mono", "./ui-invariants/fonts/JetBrainsMono-latin.woff2"],
].map(([family, file]) => [family, readFileSync(new URL(file, import.meta.url)).toString("base64")]);

export const pinLatinFonts = (context) => context.addInitScript((fonts) => {
  for (const [family, data] of fonts) document.fonts.add(new FontFace(family, Uint8Array.from(atob(data), (c) => c.charCodeAt(0)), { weight: "100 900" }));
}, LATIN_FONTS);
