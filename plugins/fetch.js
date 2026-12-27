// Creates the globals for requests. The arguments are functions of Go.
(startFetch, stopFetch, finishFetch, decodeText) => {
  // A plugin can have its own version of them.
  const define = (name, value) => {
    if (!(name in globalThis)) {
      Object.defineProperty(globalThis, name, { value, writable: true, configurable: true });
    }
  };

  const createError = (name, message) => Object.assign(new Error(message), { name });

  class AbortSignal {
    aborted = false;
    reason = undefined;
    onabort = null;
    #listeners = new Set();

    static abort(reason) {
      const controller = new AbortController();
      controller.abort(reason);
      return controller.signal;
    }

    static timeout(ms) {
      if (!(ms >= 0)) throw new TypeError('AbortSignal.timeout: the argument must be a number of milliseconds');
      const controller = new AbortController();
      setTimeout(() => controller.abort(createError('TimeoutError', 'The operation timed out')), Number(ms));
      return controller.signal;
    }

    static any(signals) {
      const controller = new AbortController();
      const sources = [...signals];
      const aborted = sources.find((signal) => signal.aborted);
      if (aborted) {
        controller.abort(aborted.reason);
        return controller.signal;
      }

      const onAbort = ({ target }) => {
        for (const signal of sources) signal.removeEventListener('abort', onAbort);
        controller.abort(target.reason);
      };
      for (const signal of sources) signal.addEventListener('abort', onAbort);
      return controller.signal;
    }

    addEventListener(type, listener) {
      if (type === 'abort') this.#listeners.add(listener);
    }

    removeEventListener(type, listener) {
      if (type === 'abort') this.#listeners.delete(listener);
    }

    throwIfAborted() {
      if (this.aborted) throw this.reason;
    }

    static dispatch(signal, reason) {
      if (signal.aborted) return;
      signal.aborted = true;
      signal.reason = reason ?? createError('AbortError', 'The operation was aborted');
      const event = { type: 'abort', target: signal };
      signal.onabort?.(event);
      for (const listener of [...signal.#listeners]) listener(event);
      signal.#listeners.clear();
    }
  }

  const { dispatch } = AbortSignal;
  delete AbortSignal.dispatch;

  class AbortController {
    signal = new AbortSignal();

    abort(reason) {
      dispatch(this.signal, reason);
    }
  }

  class Headers {
    #values = new Map();

    constructor(entries) {
      for (const [name, value] of entries) {
        const key = name.toLowerCase();
        this.#values.set(key, [...(this.#values.get(key) ?? []), value]);
      }
    }

    get(name) {
      return this.#values.get(String(name).toLowerCase())?.join(', ') ?? null;
    }

    getSetCookie() {
      return [...(this.#values.get('set-cookie') ?? [])];
    }

    has(name) {
      return this.#values.has(String(name).toLowerCase());
    }

    forEach(callback) {
      for (const [name, value] of this) callback(value, name, this);
    }

    *entries() {
      for (const name of [...this.#values.keys()].sort()) yield [name, this.get(name)];
    }

    *keys() {
      for (const [name] of this) yield name;
    }

    *values() {
      for (const [, value] of this) yield value;
    }

    [Symbol.iterator]() {
      return this.entries();
    }
  }

  class Response {
    #body;

    constructor({ status, statusText, url, redirected, headers }, body) {
      this.ok = status >= 200 && status < 300;
      this.status = status;
      this.statusText = statusText;
      this.url = url;
      this.redirected = redirected;
      this.headers = new Headers(headers);
      this.#body = body;
    }

    async text() {
      return decodeText(this.#body);
    }

    async json() {
      return JSON.parse(decodeText(this.#body));
    }

    async arrayBuffer() {
      return this.#body.slice(0);
    }
  }

  const headerEntries = (headers) => {
    const entries = typeof headers?.[Symbol.iterator] === 'function' ? [...headers] : Object.entries(headers ?? {});
    return entries.map(([name, value]) => [String(name), String(value)]);
  };

  const bodyData = (body) => {
    if (body === undefined || body === null) return undefined;
    if (typeof body === 'string' || body instanceof ArrayBuffer) return body;
    if (ArrayBuffer.isView(body)) {
      return body.buffer.slice(body.byteOffset, body.byteOffset + body.byteLength);
    }
    throw new TypeError('fetch: the body must be a string, an ArrayBuffer or a typed array, use JSON.stringify for an object');
  };

  let lastID = 0;

  const fetch = async (url, options) => {
    const { method = 'GET', headers, body, redirect = 'follow', signal, timeout } = options ?? {};
    if (timeout !== undefined && !(timeout > 0)) {
      throw new TypeError('fetch: the timeout must be a number of milliseconds');
    }
    if (signal?.aborted) throw signal.reason;

    const id = ++lastID;
    const request = JSON.stringify({
      id,
      url: String(url),
      method: String(method),
      headers: headerEntries(headers),
      redirect: String(redirect),
      timeout: Math.min(Math.ceil(timeout ?? 0), 2 ** 31),
    });
    const onAbort = () => stopFetch(id);
    signal?.addEventListener('abort', onAbort);

    try {
      const { response, body: data } = await startFetch(request, bodyData(body));
      const { error, name, ...result } = JSON.parse(response);
      if (error === undefined) return new Response(result, data);
      if (signal?.aborted) throw signal.reason;
      throw name === 'TypeError' ? new TypeError(error) : createError(name, error);
    } finally {
      finishFetch(id);
      signal?.removeEventListener('abort', onAbort);
    }
  };

  define('AbortSignal', AbortSignal);
  define('AbortController', AbortController);
  define('fetch', fetch);
};
