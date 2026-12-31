export interface FsFiles {
  // Returns the address of a file. The address of a private file is a link that works for
  // a short time (STORAGE_LINK_LIFETIME) and that everyone who has it can open. So only
  // give it to those who may read the file. With download, a browser saves a private file
  // instead of showing it.
  URL: (id: string, options?: { download?: boolean }) => string;
  // Returns the address of a small version of an image. The size is a name of thumbnails in
  // STORAGE. The same rules as for URL apply to private files. It throws an error if the
  // file is not an image or if there is no such size.
  Thumbnail: (id: string, size: string) => string;
}
