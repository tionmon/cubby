<script lang="ts">
  interface Props {
    value: string;
    size?: number;
  }

  let { value, size = 160 }: Props = $props();
  let svgHtml = $state('');

  $effect(() => {
    const text = value;
    if (!text) {
      svgHtml = '';
      return;
    }
    let cancelled = false;
    import('qrcode-generator').then((mod) => {
      if (cancelled) return;
      const qrcode = mod.default;
      const qr = qrcode(0, 'M');
      qr.addData(text);
      qr.make();
      svgHtml = qr.createSvgTag({ scalable: true, margin: 2 });
    });
    return () => {
      cancelled = true;
    };
  });
</script>

<div
  class="inline-flex items-center justify-center rounded-lg border border-border bg-white p-2.5"
  style={`width:${size}px;height:${size}px`}
>
  {#if svgHtml}
    <div class="w-full h-full [&>svg]:w-full [&>svg]:h-full">{@html svgHtml}</div>
  {:else}
    <div class="text-xs text-neutral-400">QR</div>
  {/if}
</div>
