// Adds a Copy button to every code block. The page works without this script.
{
  const status = document.createElement('span');
  status.className = 'sr';
  status.setAttribute('role', 'status');
  document.body.append(status);

  for (const block of document.querySelectorAll('.code')) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'copy';
    button.textContent = 'Copy';
    let timer;
    button.addEventListener('click', async () => {
      let message = 'Copied';
      try {
        await navigator.clipboard.writeText(block.querySelector('code').textContent.trim());
      } catch {
        message = 'Failed';
      }
      clearTimeout(timer);
      button.textContent = message;
      status.textContent = message === 'Copied' ? 'Code copied' : 'The code could not be copied';
      timer = setTimeout(() => {
        button.textContent = 'Copy';
        status.textContent = '';
      }, 2000);
    });
    block.append(button);
  }
}
