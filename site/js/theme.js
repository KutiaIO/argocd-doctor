// The theme button. Load it in the head without defer, so that a saved choice applies before the first paint.
// Without a choice, or without this script, the site follows the theme of the system.
{
  const KEY = 'argocd-doctor.theme';
  const meta = document.querySelector('meta[name="color-scheme"]');
  const system = matchMedia('(prefers-color-scheme: dark)');

  const apply = (choice) => {
    meta.content = choice === 'light' || choice === 'dark' ? choice : 'light dark';
  };
  const restore = () => {
    try {
      apply(localStorage.getItem(KEY));
    } catch {
      // Storage is blocked: the choice lasts until the page is left.
    }
  };

  restore();
  // The choice made in another tab, or on a page visited before going back to this one.
  addEventListener('storage', restore);
  addEventListener('pageshow', (event) => { if (event.persisted) restore(); });

  document.addEventListener('click', (event) => {
    if (!event.target.closest('.theme')) return;
    const preferred = system.matches ? 'dark' : 'light';
    const current = meta.content === 'light dark' ? preferred : meta.content;
    const next = current === 'dark' ? 'light' : 'dark';
    // Going back to the theme of the system means following it again.
    const choice = next === preferred ? null : next;
    apply(choice);
    try {
      if (choice) localStorage.setItem(KEY, choice);
      else localStorage.removeItem(KEY);
    } catch {
      // Storage is blocked: the page still changes.
    }
  });
}
