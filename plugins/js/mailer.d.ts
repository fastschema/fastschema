export interface FsMail {
  // Addresses without a name, such as user@example.com. A mail can have at most 50
  // recipients in to, cc and bcc.
  to: string | string[];
  cc?: string | string[];
  bcc?: string | string[];
  subject: string;
  // A plain text. Its characters and line breaks are converted to HTML.
  body?: string;
  // HTML instead of body. Escape the values of users in it.
  html?: string;
}

export interface FsMailer {
  // Sends a mail with the default mail client. The sender is the one of the mail
  // configuration. The call returns when the mail server has accepted the mail, and
  // throws if it did not. The reason is only in the log.
  Send: (mail: FsMail) => void;
}
