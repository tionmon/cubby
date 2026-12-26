export interface User {
  id: number;
  username: string;
  role: 'admin' | 'user';
  oidc_sub?: string;
  disabled: boolean;
  created_at: number;
}

export interface MountCaps {
  presign: boolean;
  server_copy: boolean;
  rename: boolean;
  thumbnails: boolean;
}

export interface MountInfo {
  id: string;
  name: string;
  driver: 'local' | 's3' | 'webdav';
  read_only: boolean;
  direct: boolean;
  source: 'db' | 'env' | 'cli' | 'internal';
  sort: number;
  caps: MountCaps;
  perm: number;
}

export interface Entry {
  name: string;
  path: string;
  size: number;
  mod_time: string;
  is_dir: boolean;
  mime?: string;
  etag?: string;
}

export interface ShareItem {
  id: number;
  share_id: string;
  mount_id?: string;
  path?: string;
  name: string;
  size: number;
  mime: string;
  managed: boolean;
}

export interface Share {
  id: string;
  kind: 'code' | 'link' | 'dropzone';
  code?: string;
  code_formatted?: string;
  slug?: string;
  owner_id?: number;
  title: string;
  text_content?: string;
  mount_id?: string;
  path?: string;
  has_password: boolean;
  expires_at?: number;
  max_downloads?: number;
  downloads: number;
  max_file_size?: number;
  max_total_size?: number;
  total_uploaded: number;
  minimal: boolean;
  revoked: boolean;
  created_at: number;
  items?: ShareItem[];
  locked?: boolean;
  is_dir?: boolean;
}

export interface InboxItem {
  id: number;
  source: 'dropzone' | 'localsend' | 'guest';
  share_id?: string;
  sender: string;
  note: string;
  mount_id: string;
  path: string;
  name: string;
  size: number;
  mime: string;
  read: boolean;
  created_at: number;
}

export interface MemoAttachment {
  id?: number;
  mount_id: string;
  path: string;
  name: string;
  size: number;
  mime: string;
}

export interface Memo {
  id: number;
  uid: string;
  creator_id: number;
  creator_name?: string;
  content: string;
  visibility: 'private' | 'protected' | 'public';
  pinned: boolean;
  archived: boolean;
  tags: string[];
  attachments: MemoAttachment[];
  created_at: number;
  updated_at: number;
}

export interface TagCount {
  tag: string;
  count: number;
}

export interface DayCount {
  date: string;
  count: number;
}

export interface Peer {
  id: string;
  alias: string;
  device_model: string;
  device_type: string;
  ip: string;
  port: number;
  protocol: string;
  last_seen: number;
}

export interface PendingLANRequest {
  id: string;
  sender: { alias: string; deviceModel: string; deviceType: string };
  sender_ip: string;
  files: { id: string; fileName: string; size: number }[];
  created_at: number;
}

export interface GuestPolicy {
  upload_enabled: boolean;
  max_file_size: number;
  max_expire_seconds: number;
  quota: number;
}

export interface StarItem {
  mount_id: string;
  path: string;
  group_name: string;
  created_at: number;
}

export interface RecentItem {
  mount_id: string;
  path: string;
  ts: number;
}
