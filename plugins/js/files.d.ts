export interface FsFiles {
  // Returns the address of a file. The address of a private file is a link that works for
  // a short time (STORAGE_LINK_LIFETIME) and that everyone who has it can open. So only
  // give it to those who may read the file. With download, a browser saves a private file
  // instead of showing it.
  URL: (id: string, options?: { download?: boolean }) => string;
}
