import { api, apiDelete, apiPatch, apiPost, apiPut } from './api';
import type { GuestPolicy, MountInfo, StarItem, User } from './types';

interface MeResponse {
  user: User | null;
  needs_setup: boolean;
  unread_inbox: number;
  guest: GuestPolicy;
  oidc: { enabled: boolean; display_name?: string };
  version: string;
  preview_origin?: string;
  public_url?: string;
}

class AppStore {
  loaded = $state(false);
  user = $state<User | null>(null);
  needsSetup = $state(false);
  unreadInbox = $state(0);
  guest = $state<GuestPolicy>({ upload_enabled: false, max_file_size: 104857600, max_expire_seconds: 86400, quota: 2147483648 });
  oidc = $state<{ enabled: boolean; display_name?: string }>({ enabled: false });
  version = $state('0.1.0');
  previewOrigin = $state('');
  mounts = $state<MountInfo[]>([]);
  stars = $state<StarItem[]>([]);
  starGroups = $state<string[]>([]);

  async bootstrap() {
    try {
      const me = await api<MeResponse>('/api/auth/me');
      this.user = me.user;
      this.needsSetup = me.needs_setup;
      this.unreadInbox = me.unread_inbox || 0;
      if (me.guest) this.guest = me.guest;
      if (me.oidc) this.oidc = me.oidc;
      this.version = me.version || '0.1.0';
      this.previewOrigin = me.preview_origin || '';

      await this.refreshMounts();
      if (this.user) {
        await this.refreshStars();
      }
    } catch {
      this.user = null;
    } finally {
      this.loaded = true;
    }
  }

  async refreshMounts() {
    try {
      const res = await api<{ mounts: MountInfo[] }>('/api/mounts');
      this.mounts = res.mounts || [];
    } catch {
      this.mounts = [];
    }
  }

  async refreshStars() {
    if (!this.user) {
      this.stars = [];
      this.starGroups = [];
      return;
    }
    try {
      const res = await api<{ stars: StarItem[]; groups?: string[] }>('/api/me/stars');
      this.stars = res.stars || [];
      this.starGroups = res.groups || [];
    } catch {
      this.stars = [];
      this.starGroups = [];
    }
  }

  async refreshInboxCount() {
    if (!this.user) return;
    try {
      const res = await api<{ unread: number }>('/api/inbox');
      this.unreadInbox = res.unread || 0;
    } catch {}
  }

  isStarred(mountId: string, path: string): boolean {
    return this.stars.some((s) => s.mount_id === mountId && s.path === path);
  }

  async toggleStar(mountId: string, path: string, groupName = '') {
    if (!this.user) return;
    if (this.isStarred(mountId, path)) {
      await apiDelete('/api/me/stars', { mount_id: mountId, path });
      this.stars = this.stars.filter((s) => !(s.mount_id === mountId && s.path === path));
    } else {
      await apiPut('/api/me/stars', { mount_id: mountId, path, group_name: groupName });
      await this.refreshStars();
    }
  }

  async moveStarToGroup(mountId: string, path: string, groupName: string) {
    if (!this.user) return;
    await apiPatch('/api/me/stars', { mount_id: mountId, path, group_name: groupName });
    await this.refreshStars();
  }

  async createStarGroup(name: string) {
    await apiPost('/api/me/star-groups', { name });
    await this.refreshStars();
  }

  async renameStarGroup(from: string, to: string) {
    await apiPatch('/api/me/star-groups', { from, to });
    await this.refreshStars();
  }

  async deleteStarGroup(name: string) {
    await apiDelete('/api/me/star-groups', { name });
    await this.refreshStars();
  }

  async login(username: string, password: string) {
    const res = await apiPost<{ user: User }>('/api/auth/login', { username, password });
    this.user = res.user;
    this.needsSetup = false;
    await this.bootstrap();
  }

  async setup(token: string, username: string, password: string) {
    const res = await apiPost<{ user: User }>('/api/auth/setup', { token, username, password });
    this.user = res.user;
    this.needsSetup = false;
    await this.bootstrap();
  }

  async logout() {
    await apiPost('/api/auth/logout');
    this.user = null;
    this.stars = [];
    this.starGroups = [];
    this.unreadInbox = 0;
    await this.refreshMounts();
  }
}

export const appStore = new AppStore();
