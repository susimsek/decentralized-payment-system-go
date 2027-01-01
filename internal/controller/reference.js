(() => {
  const selector = '.introduction-description-heading:not([id]) .markdown pre';
  const summaries = new Map();

  function addOperationSummaries() {
    document.querySelectorAll('.endpoints-card a.endpoint').forEach((link) => {
      if (link.querySelector('.reference-endpoint-summary')) return;
      const match = /^#tag\/[^/]+\/(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|TRACE)(\/.*)$/i.exec(link.getAttribute('href') || '');
      if (!match) return;
      const method = match[1].toUpperCase();
      const path = decodeURIComponent(match[2]);
      const summary = summaries.get(`${method} ${path}`);
      if (!summary) return;

      const label = document.createElement('span');
      label.className = 'reference-endpoint-summary';
      label.textContent = summary;
      link.setAttribute('aria-label', `${summary}, ${method} ${path}`);
      link.append(label);
    });
  }

  fetch(new URL('openapi.json', document.baseURI))
    .then((response) => response.ok ? response.json() : Promise.reject(new Error('OpenAPI document unavailable')))
    .then((spec) => {
      Object.entries(spec.paths || {}).forEach(([path, operations]) => {
        Object.entries(operations).forEach(([method, operation]) => {
          if (operation?.summary) summaries.set(`${method.toUpperCase()} ${path}`, operation.summary);
        });
      });
      addOperationSummaries();
    })
    .catch(() => {});

  function addBrand() {
    const sidebar = document.querySelector('.t-doc__sidebar');
    if (!sidebar || sidebar.querySelector('.reference-brand')) return;

    const brand = document.createElement('div');
    brand.className = 'reference-brand';
    const api = document.createElement('span');
    api.textContent = 'API';
    brand.append('Payment ', api);
    sidebar.prepend(brand);
  }

  function addCopyButtons() {
    document.querySelectorAll(selector).forEach((block) => {
      const code = block.querySelector('code');
      if (!code || block.querySelector('.reference-copy')) return;

      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'reference-copy';
      button.textContent = 'Copy';
      button.setAttribute('aria-label', 'Copy example');
      button.setAttribute('aria-live', 'polite');
      button.addEventListener('click', async () => {
        try {
          await navigator.clipboard.writeText(code.textContent);
          button.textContent = 'Copied';
          button.setAttribute('aria-label', 'Example copied');
        } catch {
          button.textContent = 'Copy failed';
          button.setAttribute('aria-label', 'Could not copy example');
        }
        window.setTimeout(() => {
          button.textContent = 'Copy';
          button.setAttribute('aria-label', 'Copy example');
        }, 2000);
      });
      block.append(button);
    });
  }

  function addRequestCopyButtons() {
    document.querySelectorAll('.request-card').forEach((card) => {
      const picker = card.querySelector('[data-testid="client-picker"]');
      const controls = picker?.parentElement?.parentElement;
      if (!controls || controls.querySelector('.reference-request-copy')) return;

      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'reference-request-copy';
      button.textContent = 'Copy';
      button.setAttribute('aria-label', 'Copy request example');
      button.setAttribute('aria-live', 'polite');
      button.addEventListener('click', async () => {
        try {
          const code = card.querySelector('.request-editor-section pre code');
          if (!code) throw new Error('Request example unavailable');
          await navigator.clipboard.writeText(code.textContent);
          button.textContent = 'Copied';
          button.setAttribute('aria-label', 'Request example copied');
        } catch {
          button.textContent = 'Copy failed';
          button.setAttribute('aria-label', 'Could not copy request example');
        }
        window.setTimeout(() => {
          button.textContent = 'Copy';
          button.setAttribute('aria-label', 'Copy request example');
        }, 2000);
      });
      controls.append(button);
    });
  }

  function enhanceReference() {
    addBrand();
    addCopyButtons();
    addRequestCopyButtons();
    addOperationSummaries();
  }

  new MutationObserver(enhanceReference).observe(document.body, { childList: true, subtree: true });
  enhanceReference();
})();
