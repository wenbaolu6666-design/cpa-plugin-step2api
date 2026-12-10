import '../src/styles/layers.css';
import '../src/styles/index.css';
import { useState } from 'react';
import { createRoot } from 'react-dom/client';
import { I18nProvider } from '../src/i18n';
import { PluginConfigDialog } from '../src/pages/PluginConfigDialog';
import { normalizePluginList, pluginsApi } from '../src/services/plugins';
import schema from './schema.json';

const plugin = normalizePluginList({ plugins_enabled: true, plugins: [schema] }).plugins[0];

pluginsApi.getConfig = async () => ({
  enabled: true, default_thinking: true, default_effort: 'high', default_web_search: true,
  playground_temperature: 0.35, playground_web_search: 'inherit', task_effort: 'auto',
});
pluginsApi.patchConfig = async (_id, patch) => {
  document.body.dataset.savedConfig = JSON.stringify(patch);
  return { status: 'ok' };
};

function Fixture() {
  const [open, setOpen] = useState(true);
  return <I18nProvider syncNativeLocale={false}>
    {open && <PluginConfigDialog plugin={plugin} onClose={() => setOpen(false)} onSaved={() => {}} />}
  </I18nProvider>;
}

createRoot(document.getElementById('root')!).render(<Fixture />);
