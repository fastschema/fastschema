'use strict';

/**
 * Calls an API with a key. It needs these settings:
 *
 * APP_PLUGIN_FETCH_HOSTS=api.example.com
 * APP_PLUGIN_SECRETS=EXAMPLE_API_KEY
 * EXAMPLE_API_KEY=the key
 *
 * @param {FsContext} ctx
 */
export const remote = async (ctx) => {
  const id = encodeURIComponent(ctx.Arg('id', '1'));
  const res = await fetch('https://api.example.com/items/' + id, {
    headers: { Authorization: 'Bearer ' + $secret('EXAMPLE_API_KEY') },
    timeout: 3000,
  });

  if (!res.ok) {
    throw new Error('the API answered with status ' + res.status);
  }

  return res.json();
};

/**
 * Sends a mail. It needs APP_PLUGIN_MAIL=true and a mail client in MAIL.
 *
 * @param {FsContext} ctx
 */
export const mail = (ctx) => {
  $mailer().Send({
    to: ctx.User().email,
    subject: 'Hello',
    body: 'Hello from the plugin',
  });

  return 'sent';
};
