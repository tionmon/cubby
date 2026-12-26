import { api, apiPost } from './api';
import { joinPath } from './format';
import type { MountInfo } from './types';

export interface UploadTask {
  id: string;
  name: string;
  size: number;
  loaded: number;
  speed: number; // bytes/sec
  status: 'queued' | 'uploading' | 'paused' | 'done' | 'error';
  error?: string;
  mode?: 'direct-s3' | 'tus';
  mountId: string;
  destPath: string;
  abort?: () => void;
}

function isAbortError(err: unknown): boolean {
  return (err instanceof DOMException || err instanceof Error) && err.name === 'AbortError';
}

class UploadManager {
  tasks = $state<UploadTask[]>([]);
  expanded = $state(false);
  onMountChanged?: (mountId: string) => void;
  private cancelledIds = new Set<string>();

  get activeCount(): number {
    return this.tasks.filter((t) => t.status === 'uploading' || t.status === 'queued').length;
  }

  get failedCount(): number {
    return this.tasks.filter((t) => t.status === 'error').length;
  }

  get totalSpeed(): number {
    return this.tasks.filter((t) => t.status === 'uploading').reduce((acc, t) => acc + t.speed, 0);
  }

  clearDone() {
    this.tasks = this.tasks.filter((t) => t.status !== 'done' && t.status !== 'error');
  }

  cancel(id: string) {
    this.cancelledIds.add(id);
    const t = this.tasks.find((x) => x.id === id);
    if (t?.abort) t.abort();
    this.tasks = this.tasks.filter((x) => x.id !== id);
  }

  async enqueueFiles(mount: MountInfo, dirPath: string, files: FileList | File[]) {
    const arr = Array.from(files);
    for (const file of arr) {
      const destPath = joinPath(dirPath, file.name);
      const id = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
      const task: UploadTask = {
        id,
        name: file.name,
        size: file.size,
        loaded: 0,
        speed: 0,
        status: 'uploading',
        mountId: mount.id,
        destPath,
      };
      this.tasks = [task, ...this.tasks];
      void this.runUpload(task.id, mount, destPath, file);
    }
  }

  private updateTask(id: string, patch: Partial<UploadTask>) {
    this.tasks = this.tasks.map((t) => (t.id === id ? { ...t, ...patch } : t));
  }

  private async runUpload(taskId: string, mount: MountInfo, destPath: string, file: File) {
    try {
      if (this.cancelledIds.has(taskId)) return;

      // Try S3 presigned multipart direct upload first when enabled; auto-fallback to tus on CORS/network failure!
      if (mount.direct && mount.caps?.presign && file.size > 0) {
        try {
          await this.uploadS3Direct(taskId, mount.id, destPath, file);
          if (this.cancelledIds.has(taskId)) return;
          this.updateTask(taskId, { status: 'done', loaded: file.size, speed: 0, mode: 'direct-s3', abort: undefined });
          this.onMountChanged?.(mount.id);
          return;
        } catch (err) {
          if (this.cancelledIds.has(taskId) || isAbortError(err)) {
            return;
          }
          // Fallback seamlessly to server-side tus streaming proxy
          this.updateTask(taskId, { loaded: 0, speed: 0, abort: undefined });
        }
      }

      if (this.cancelledIds.has(taskId)) return;

      try {
        await this.uploadTus(taskId, mount.id, destPath, file);
        if (this.cancelledIds.has(taskId)) return;
        this.updateTask(taskId, { status: 'done', loaded: file.size, speed: 0, mode: 'tus', abort: undefined });
        this.onMountChanged?.(mount.id);
      } catch (err) {
        if (this.cancelledIds.has(taskId) || isAbortError(err)) return;
        this.updateTask(taskId, {
          status: 'error',
          speed: 0,
          abort: undefined,
          error: err instanceof Error ? err.message : '上传失败',
        });
      }
    } finally {
      this.cancelledIds.delete(taskId);
    }
  }

  private async uploadS3Direct(taskId: string, mountId: string, destPath: string, file: File) {
    const controller = new AbortController();
    this.updateTask(taskId, { abort: () => controller.abort() });

    if (this.cancelledIds.has(taskId)) {
      throw new DOMException('Upload cancelled', 'AbortError');
    }

    const plan = await api<{
      upload_id: string;
      part_size: number;
      parts: { part_number: number; url: string }[];
    }>(`/api/fs/${encodeURIComponent(mountId)}/presign`, {
      method: 'POST',
      body: JSON.stringify({
        action: 'init',
        path: destPath,
        size: file.size,
      }),
      signal: controller.signal,
    });

    const completed: { part_number: number; etag: string }[] = [];
    let uploadedBytes = 0;
    const startTs = performance.now();

    try {
      for (const p of plan.parts) {
        if (controller.signal.aborted || this.cancelledIds.has(taskId)) {
          throw new DOMException('Upload cancelled', 'AbortError');
        }
        const start = (p.part_number - 1) * plan.part_size;
        const end = Math.min(file.size, start + plan.part_size);
        const chunk = file.slice(start, end);
        const res = await fetch(p.url, { method: 'PUT', body: chunk, signal: controller.signal });
        if (!res.ok) throw new Error(`S3 part ${p.part_number} HTTP ${res.status}`);
        const etag = (res.headers.get('ETag') || '').replace(/"/g, '');
        completed.push({ part_number: p.part_number, etag });
        uploadedBytes += chunk.size;
        const elapsed = Math.max(0.1, (performance.now() - startTs) / 1000);
        this.updateTask(taskId, {
          loaded: uploadedBytes,
          speed: uploadedBytes / elapsed,
          mode: 'direct-s3',
        });
      }
      if (controller.signal.aborted || this.cancelledIds.has(taskId)) {
        throw new DOMException('Upload cancelled', 'AbortError');
      }
      await api(`/api/fs/${encodeURIComponent(mountId)}/presign`, {
        method: 'POST',
        body: JSON.stringify({
          action: 'complete',
          path: destPath,
          upload_id: plan.upload_id,
          parts: completed,
        }),
        signal: controller.signal,
      });
    } catch (err) {
      await apiPost(`/api/fs/${encodeURIComponent(mountId)}/presign`, {
        action: 'abort',
        path: destPath,
        upload_id: plan.upload_id,
      }).catch(() => {});
      throw err;
    }
  }

  private async uploadTus(taskId: string, mountId: string, destPath: string, file: File) {
    if (this.cancelledIds.has(taskId)) return;
    const tus = await import('tus-js-client');
    if (this.cancelledIds.has(taskId)) return;

    return new Promise<void>((resolve, reject) => {
      let settled = false;
      const done = (fn: () => void) => {
        if (settled) return;
        settled = true;
        fn();
      };

      const startTs = performance.now();
      const upload = new tus.Upload(file, {
        endpoint: '/api/uploads',
        chunkSize: 4 * 1024 * 1024,
        retryDelays: [0, 1000, 3000],
        headers: { 'X-Cubby': '1' },
        metadata: {
          target: 'mount',
          mount: mountId,
          path: destPath,
          filename: file.name,
        },
        onProgress: (bytesUploaded) => {
          if (this.cancelledIds.has(taskId)) return;
          const elapsed = Math.max(0.1, (performance.now() - startTs) / 1000);
          this.updateTask(taskId, {
            loaded: bytesUploaded,
            speed: bytesUploaded / elapsed,
            mode: 'tus',
          });
        },
        onError: (err) => {
          if (this.cancelledIds.has(taskId)) {
            done(() => resolve());
            return;
          }
          done(() => reject(err));
        },
        onSuccess: () => done(() => resolve()),
      });

      this.updateTask(taskId, {
        abort: () => {
          void upload.abort(true).catch(() => {});
          done(() => resolve());
        },
      });

      if (this.cancelledIds.has(taskId)) {
        void upload.abort(true).catch(() => {});
        done(() => resolve());
        return;
      }

      upload.start();
    });
  }
}

export const uploader = new UploadManager();
