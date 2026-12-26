<script lang="ts">
  import { appStore } from '$lib/auth.svelte';
  import { router } from '$lib/router.svelte';
  import { theme } from '$lib/theme.svelte';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import { KeyRound, Sun, Moon, Monitor, ShieldCheck } from '@lucide/svelte';

  let username = $state('');
  let password = $state('');
  let setupToken = $state(router.query.get('setup') || '');
  let loading = $state(false);
  let error = $state('');

  let isSetupMode = $derived(appStore.needsSetup);

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    loading = true;
    error = '';
    try {
      if (isSetupMode) {
        await appStore.setup(setupToken.trim(), username.trim(), password);
      } else {
        await appStore.login(username.trim(), password);
      }
      const firstMount = appStore.mounts[0]?.id;
      router.replace(firstMount ? `/files/${firstMount}` : '/');
    } catch (err) {
      error = err instanceof Error ? err.message : '操作失败';
    } finally {
      loading = false;
    }
  }
</script>

<div class="min-h-screen flex flex-col items-center justify-center p-4 bg-background text-foreground">
  <div class="absolute top-4 right-4 flex items-center gap-2">
    <a
      href="/c"
      class="inline-flex h-8 items-center gap-1.5 rounded-[var(--radius)] border border-border px-3 text-xs font-medium text-muted-foreground hover:bg-accent hover:text-foreground"
    >
      <KeyRound size={13} /> 取件码提取
    </a>
    <Button size="icon" variant="outline" onclick={() => theme.cycle()} title="切换主题">
      {#if theme.pref === 'light'}<Sun size={14} />{:else if theme.pref === 'dark'}<Moon size={14} />{:else}<Monitor size={14} />{/if}
    </Button>
  </div>

  <div class="w-full max-w-sm rounded-[var(--radius)] border border-border bg-card p-6 shadow-sm space-y-5">
    <div class="flex items-center gap-3">
      <img src="/favicon.svg" alt="Cubby" class="h-9 w-9 rounded-lg" />
      <div>
        <h1 class="text-base font-semibold tracking-tight">Cubby · 格子</h1>
        <p class="text-xs text-muted-foreground">
          {isSetupMode ? '首次启动：创建管理员账号' : '文件 · 分享 · 笔记 · 局域网快传'}
        </p>
      </div>
    </div>

    <form onsubmit={handleSubmit} class="space-y-3.5 text-xs">
      {#if isSetupMode}
        <div>
          <label class="block text-muted-foreground mb-1" for="setup-token">终端初始化 Token</label>
          <Input id="setup-token" bind:value={setupToken} placeholder="从服务端启动日志粘贴一次性 Token" required />
        </div>
      {/if}
      <div>
        <label class="block text-muted-foreground mb-1" for="login-user">用户名</label>
        <Input id="login-user" bind:value={username} autocomplete="username" placeholder="admin" required />
      </div>
      <div>
        <label class="block text-muted-foreground mb-1" for="login-pass">密码</label>
        <Input id="login-pass" type="password" bind:value={password} autocomplete={isSetupMode ? 'new-password' : 'current-password'} placeholder="••••••••" required />
      </div>

      {#if error}
        <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-destructive">{error}</div>
      {/if}

      <Button type="submit" variant="primary" class="w-full h-9" disabled={loading}>
        {loading ? '请稍候…' : isSetupMode ? '完成初始化并进入' : '登录'}
      </Button>
    </form>

    {#if !isSetupMode && appStore.oidc.enabled}
      <div class="relative py-1">
        <div class="absolute inset-0 flex items-center"><div class="w-full border-t border-border"></div></div>
        <div class="relative flex justify-center text-[11px]"><span class="bg-card px-2 text-muted-foreground">或</span></div>
      </div>
      <a
        href="/api/auth/oidc/login"
        class="flex items-center justify-center gap-2 h-9 w-full rounded-[var(--radius)] border border-border bg-secondary text-xs font-medium hover:bg-accent"
      >
        <ShieldCheck size={14} /> 使用 {appStore.oidc.display_name || 'OIDC'} 登录
      </a>
    {/if}
  </div>
</div>
