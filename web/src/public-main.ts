import './app.css';
import { mount } from 'svelte';
import PublicApp from './PublicApp.svelte';

mount(PublicApp, {
  target: document.getElementById('app')!,
});
