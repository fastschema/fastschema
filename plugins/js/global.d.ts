import { FsArg, FsMeta, FsResource, FsResourceHandler } from './resource';
import {
  FsDb,
  FsQueryOption as _FsQueryOption,
  FsDbExecResult as _FsDbExecResult,
  FsDbPredicate as _FsDbPredicate,
} from './db';
import { FsFile, FsUser } from './content';
import { FsContext as _FsContext } from './contex';
import { FsAppConfig as _FsAppConfig } from './config';
import { FsLogger as _FsLogger } from './logger';
import { FsFetchOptions, FsFetchResponse } from './fetch';
import { FsMailer as _FsMailer } from './mailer';
import { FsJob as _FsJob, FsJobContext as _FsJobContext } from './job';
import { FsFiles as _FsFiles } from './files';
import {
  SchemaRawData as _SchemaRawData,
  FsEntity as _FsEntity,
} from './schema';

export interface _FsPlugin {
  name: string;
  resources: FsResource;
}

declare global {
  interface FsPlugin extends _FsPlugin {}
  interface FsContext extends _FsContext {}
  interface FsAppConfig extends _FsAppConfig {}
  interface FsQueryOption extends _FsQueryOption {}
  interface FsSchema extends SchemaRawData {}
  interface FsDbExecResult extends _FsDbExecResult {}
  interface SchemaRawData extends _SchemaRawData {}
  interface FsDbPredicate extends _FsDbPredicate {}
  interface FsEntity extends _FsEntity {}
  interface FsLogger extends _FsLogger {}
  interface FsMailer extends _FsMailer {}
  interface FsJob extends _FsJob {}
  type FsJobContext = _FsJobContext;
  interface FsFiles extends _FsFiles {}

  const $db: () => FsDb;
  const $context: () => FsContext;
  const $logger: () => FsLogger;

  // Throws if APP_PLUGIN_MAIL is not true.
  const $mailer: () => FsMailer;

  // Makes the addresses of files, also of private ones.
  const $files: () => FsFiles;

  // Returns the value of an environment variable, or undefined if it is not set.
  // Throws if the name is not in APP_PLUGIN_SECRETS.
  const $secret: (name: string) => string | undefined;

  // Calls an HTTP API. The promise is rejected if the host is not in
  // APP_PLUGIN_FETCH_HOSTS. See fetch.d.ts for the differences to a browser.
  function fetch(url: string, options?: FsFetchOptions): Promise<FsFetchResponse>;
}
