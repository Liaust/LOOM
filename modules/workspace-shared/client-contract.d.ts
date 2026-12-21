export interface ResourceRef {
  root: string;
  path: string;
  node_id?: string;
  box_id?: string;
}

export interface FileEntry extends ResourceRef {
  name: string;
  kind: 'file' | 'directory';
  size: number;
  modified_at: string;
  revision?: string;
  availability: 'local' | 'remote' | 'cached' | 'pinned';
  writable: boolean;
}

export interface SavedFile extends FileEntry {
  text: string;
  operation_id?: string;
  durability: 'device';
  source_state: 'local_only' | 'queued' | 'pending' | 'accepted' | 'conflict' | 'held';
}

export interface LocalWorkspace {
  list(input: ResourceRef): Promise<{ entries: FileEntry[]; complete: boolean }>;
  read(input: ResourceRef): Promise<SavedFile>;
  save(input: ResourceRef & { text: string; expected_revision: string; operation_id: string }): Promise<SavedFile>;
  create(input: ResourceRef & { directory: boolean; text?: string; operation_id: string }): Promise<FileEntry>;
  move(input: ResourceRef & { target: string; expected_revision: string; operation_id: string }): Promise<FileEntry>;
  remove(input: ResourceRef & { expected_revision: string; operation_id: string }): Promise<{ operation_id: string; recovery_id: string }>;
}
