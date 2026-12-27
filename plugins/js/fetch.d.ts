export interface FsFetchOptions {
  method?: string;
  // Headers that the client sets, such as Host and Content-Length, are refused.
  headers?: Record<string, string | number> | Iterable<[string, string]>;
  body?: string | ArrayBuffer | ArrayBufferView | null;
  // follow (default) follows up to 10 redirects, error rejects them and manual returns
  // the redirect itself. Other hosts do not get headers such as Authorization.
  redirect?: 'follow' | 'error' | 'manual';
  // From an AbortController.
  signal?: AbortSignal | null;
  // Milliseconds for the request and its response. APP_PLUGIN_FETCH_TIMEOUT is the
  // default and the maximum. Not a part of the web standard.
  timeout?: number;
}

export interface FsFetchHeaders extends Iterable<[string, string]> {
  // Several values of a header are joined with a comma.
  get: (name: string) => string | null;
  getSetCookie: () => string[];
  has: (name: string) => boolean;
  forEach: (callback: (value: string, name: string, headers: FsFetchHeaders) => void) => void;
  entries: () => IterableIterator<[string, string]>;
  keys: () => IterableIterator<string>;
  values: () => IterableIterator<string>;
}

// Unlike in a browser:
// - The whole response is received before the promise is resolved. So there is no body
//   stream, and text(), json() and arrayBuffer() can be called more than once.
// - A response with more than APP_PLUGIN_FETCH_MAX_SIZE bytes rejects the promise.
// - With redirect: 'manual', the status and the headers of the redirect are readable.
// - There are no Request, Response and Headers classes, no blob() and no formData().
// - A request that runs when the function of the plugin ends is canceled. Use await.
export interface FsFetchResponse {
  readonly ok: boolean;
  readonly status: number;
  readonly statusText: string;
  readonly url: string;
  readonly redirected: boolean;
  readonly headers: FsFetchHeaders;
  text: () => Promise<string>;
  json: <T = any>() => Promise<T>;
  arrayBuffer: () => Promise<ArrayBuffer>;
}
