declare module "*?worker" {
	const factory: new () => Worker;
	export default factory;
}

declare module "*?url" {
	const url: string;
	export default url;
}
