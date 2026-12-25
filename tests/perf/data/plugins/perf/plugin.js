// The API and the hook that the load test of the plugins calls.
const ping = () => 'pong';

const latest = async (ctx) => {
  const posts = await $db().Builder('post').Select(['id', 'title']).Limit(10).Get(ctx);
  return posts.length;
};

const preDBCreate = (ctx, schema, data) => {
  if (schema.Name === 'tag') {
    data.Set('name', `${data.Get('name')}!`);
  }
};

const Config = (config) => {
  config.OnPreDBCreate(preDBCreate);
};

const Init = (plugin) => {
  plugin.resources.Group('perf').Add(ping, { public: true }).Add(latest, { public: true });
};

export default { Config, Init, ping, latest, preDBCreate };
