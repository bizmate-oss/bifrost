// Deep-merges the add-on's translation strings (addons/ui/locales/<lng>.json, keyed by namespace)
// into a copy of the upstream catalogs. Only ever run on the temporary build copy.
import fs from "node:fs";
import path from "node:path";

const [, , srcDir, dstDir] = process.argv;
const merge = (dst, src) => {
	for (const [k, v] of Object.entries(src)) {
		dst[k] = v && typeof v === "object" && !Array.isArray(v) ? merge(dst[k] ?? {}, v) : v;
	}
	return dst;
};
for (const file of fs.readdirSync(srcDir)) {
	const lng = path.basename(file, ".json");
	const add = JSON.parse(fs.readFileSync(path.join(srcDir, file), "utf8"));
	for (const [ns, values] of Object.entries(add)) {
		const target = path.join(dstDir, lng, `${ns}.json`);
		const current = JSON.parse(fs.readFileSync(target, "utf8"));
		fs.writeFileSync(target, JSON.stringify(merge(current, values), null, "\t") + "\n");
	}
}
