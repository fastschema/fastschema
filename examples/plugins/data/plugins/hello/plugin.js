import productSchema from './schemas/product.json';
import {
  preDBQuery,
  postDBQuery,
  //
  preDBExec,
  postDBExec,
  //
  preDBCreate,
  postDBCreate,
  //
  preDBUpdate,
  postDBUpdate,
  //
  preDBDelete,
  postDBDelete,
  //
  preResolve,
  postResolve,
} from './hooks';

import { cleanUp } from './jobs';
import { mail, remote } from './remote';
import { hello, ping, submit, world } from './resources';

/** @param {FsAppConfig} config */
const Config = (config) => {
  config.Set({ port: '9000' });

  config.AddSchemas(productSchema);

  config.OnPreDBQuery(preDBQuery);
  config.OnPostDBQuery(postDBQuery);

  config.OnPreDBExec(preDBExec);
  config.OnPostDBExec(postDBExec);

  config.OnPreDBCreate(preDBCreate);
  config.OnPostDBCreate(postDBCreate);

  config.OnPreDBUpdate(preDBUpdate);
  config.OnPostDBUpdate(postDBUpdate);

  config.OnPreDBDelete(preDBDelete);
  config.OnPostDBDelete(postDBDelete);

  config.AddJob({
    name: 'clean-up',
    schedule: '30 3 * * *',
    timezone: 'Europe/Berlin',
    run: cleanUp,
  });

  config.OnPreResolve(preResolve);
  config.OnPostResolve(postResolve);
};

/** @param {FsPlugin} plugin */
const Init = (plugin) => {
  plugin.resources
    .Group('plugin')
    .Add(ping, { public: true })
    .Add(submit, { public: true, post: '/submit' })
    .Add(hello, { public: true })
    .Add(world, { public: true })
    .Add(remote)
    .Add(mail, { post: '/mail' });
  $logger().Info('Hello plugin initialized');
};

export default {
  Config,
  Init,
  //
  preDBQuery,
  postDBQuery,
  preDBExec,
  postDBExec,
  preDBCreate,
  postDBCreate,
  preDBUpdate,
  postDBUpdate,
  preDBDelete,
  postDBDelete,
  preResolve,
  postResolve,
  //
  ping,
  submit,
  hello,
  world,
  remote,
  mail,
  //
  cleanUp,
};
