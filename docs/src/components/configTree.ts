// One walker over the docs.yaml tree (pkg/reflectcfg FieldDoc) for every
// component, so nested blocks get the same keys on every page.

export interface FieldDoc {
	key: string;
	type: string;
	default?: string;
	enum?: string;
	required?: boolean;
	secret?: boolean;
	reloadable?: boolean;
	// A config.Native block: its keys are the fields of the library struct
	// named by `type`, and one without a default is left to the library.
	native?: boolean;
	envVar?: string;
	description?: string;
	fields?: FieldDoc[];
}

export interface CodeOnlyDoc {
	option: string;
	type: string;
	description?: string;
}

export interface ModuleDoc {
	category?: string;
	type?: string;
	package: string;
	configPath: string;
	description?: string;
	fields?: FieldDoc[];
	codeOnly?: CodeOnlyDoc[];
}

// Keys reflectcfg gives the element level of a map / slice of config structs.
export const MAP_KEY = '<name>';
export const LIST_ITEM = '[]';

// elementOf returns the element-level child of a map / slice of structs.
export function elementOf(f: FieldDoc): FieldDoc | undefined {
	const only = f.fields?.length === 1 ? f.fields[0] : undefined;
	return only && (only.key === MAP_KEY || only.key === LIST_ITEM) ? only : undefined;
}

// joinKey appends a tree key to a dotted path: `caches.<name>.ttl`, `routes[].path`.
export function joinKey(prefix: string, key: string): string {
	if (key === LIST_ITEM) return prefix + LIST_ITEM;
	return prefix ? `${prefix}.${key}` : key;
}

// A row is a leaf key or the heading of a nested block. `path` is the key
// relative to the module's config path. `native` marks a native block and
// every key inside it.
export interface Row {
	group: boolean;
	path: string;
	field: FieldDoc;
	native: boolean;
}

// flatten lists the tree depth-first. A map / slice of structs is one heading
// at its element level (`caches.<name>`), followed by the element's keys.
export function flatten(fields: FieldDoc[], prefix = '', inNative = false): Row[] {
	return fields.flatMap((f): Row[] => {
		const path = joinKey(prefix, f.key);
		const native = inNative || !!f.native;
		if (!f.fields?.length) return [{ group: false, path, field: f, native }];

		const elem = elementOf(f);
		if (!elem) return [{ group: true, path, field: f, native }, ...flatten(f.fields, path, native)];

		const elemPath = joinKey(path, elem.key);
		const heading = { ...f, description: f.description ?? elem.description };
		return [{ group: true, path: elemPath, field: heading, native }, ...flatten(elem.fields ?? [], elemPath, native)];
	});
}

// headingFor names a config path without its instance placeholder.
export function headingFor(configPath: string): string {
	return configPath.replace(/\.<name>$/, '');
}

// The instance placeholder is the first <name> of a module path; later ones
// are map keys the reader picks, and a bound path (config.Bind) has neither.
// The concrete* helpers show the `default` instance and leave the rest alone.
export function concretePath(configPath: string): string {
	return configPath.replace(MAP_KEY, 'default');
}

export function concreteKey(configPath: string, path: string): string {
	return `${concretePath(configPath)}.${path}`;
}

export function concreteEnv(configPath: string, envVar: string): string {
	return configPath.includes(MAP_KEY) ? envVar.replace('<NAME>', 'DEFAULT') : envVar;
}
