/* StegaChat frontend — vanilla JS, no build step. */
(() => {
  'use strict';

  const STORAGE_KEY = 'stegachat.v1';
  const CUSTOM_PRESET = '__custom__';
  const DEFAULT_SCENARIOS = [
    'Two devs debugging Docker',
    'Friends planning pizza night',
    'Colleagues discussing deadlines',
    'Roommates picking a movie',
    'Travel buddies planning a weekend',
  ];

  const FALLBACK_FORMULAS = [
    {
      id: 'first_letter',
      label: 'First letter of each word',
      description: 'Each cover word starts with the next letter of the secret.',
    },
  ];

  const FALLBACK_CONFIG = {
    formulas: FALLBACK_FORMULAS,
    default_formula: 'first_letter',
    soft_secret_limit: 36,
    max_secret_length: 64,
    scenarios: DEFAULT_SCENARIOS,
  };

  // Mirrors foldLatinUpper in stega.go so the live counter and preview agree
  // with the server's normalizeSecret().
  const FOLD_GROUPS = {
    A: 'ÀÁÂÃÄÅĀĂĄǍǞǠǺȀȂȦȺḀẠẢẤẦẨẪẬẮẰẲẴẶ',
    B: 'ƁƂḂḄḆ',
    C: 'ÇĆĈĊČƇḈ',
    D: 'ÐĎĐƊƋḊḌḎḐḒ',
    E: 'ÈÉÊËĒĔĖĘĚȄȆȨḔḖḘḚḜẸẺẼẾỀỂỄỆ',
    F: 'ƑḞ',
    G: 'ĜĞĠĢƓǦǴḠ',
    H: 'ĤĦȞḢḤḦḨḪ',
    I: 'ÌÍÎÏĨĪĬĮİƗǏȈȊḬḮỈỊ',
    J: 'ĴɈ',
    K: 'ĶƘǨḰḲḴ',
    L: 'ĹĻĽĿŁȽḶḸḺḼ',
    M: 'ḾṀṂ',
    N: 'ÑŃŅŇŊƝǸṄṆṈṊ',
    O: 'ÒÓÔÕÖØŌŎŐƠǑǪǬǾȌȎȪȬȮȰṌṎṐṒỌỎỐỒỔỖỘỚỜỞỠỢ',
    P: 'ƤṔṖ',
    R: 'ŔŖŘȐȒɌṘṚṜṞ',
    S: 'ŚŜŞŠȘṠṢṤṦṨ',
    T: 'ŢŤŦƬƮȚṪṬṮṰ',
    U: 'ÙÚÛÜŨŪŬŮŰŲƯǓǕǗǙǛȔȖṲṴṶṸṺỤỦỨỪỬỮỰ',
    V: 'ƲṼṾ',
    W: 'ŴẀẂẄẆẈ',
    X: 'ẊẌ',
    Y: 'ÝŸƳỲỴỶỸ',
    Z: 'ŹŻŽƵẐẒẔ',
  };

  const FOLD_MAP = new Map();
  for (const [base, chars] of Object.entries(FOLD_GROUPS)) {
    for (const ch of chars) FOLD_MAP.set(ch, base);
  }
  for (const [chars, replacement] of [
    ['ÆǢǼ', 'AE'],
    ['Œ', 'OE'],
    ['Þ', 'TH'],
    ['Ĳ', 'IJ'],
    ['ßẞ', 'SS'],
  ]) {
    for (const ch of chars) FOLD_MAP.set(ch, replacement);
  }

  const TOAST_TTL = { success: 3000, info: 3600, warn: 4800, error: 5600 };

  let els = null;
  let config = normalizeConfig(FALLBACK_CONFIG);
  let state = null;
  let busy = null; // null | { kind: 'send', sender } | { kind: 'regenerate', id }
  let idSequence = 0;

  // -------------------------------------------------------------------------
  // Small helpers
  // -------------------------------------------------------------------------

  function byId(id) {
    return document.getElementById(id);
  }

  function collapseWhitespace(value) {
    return String(value == null ? '' : value).replace(/\s+/g, ' ').trim();
  }

  function clampInt(value, min, max, fallback) {
    const n = Number(value);
    if (!Number.isFinite(n)) return fallback;
    return Math.min(max, Math.max(min, Math.trunc(n)));
  }

  function pluralize(count, singular, plural) {
    return count === 1 ? singular : plural || singular + 's';
  }

  function splitWords(text) {
    const trimmed = String(text || '').trim();
    return trimmed ? trimmed.split(/\s+/) : [];
  }

  function spaced(value) {
    return Array.from(String(value || '')).join(' ');
  }

  function cloneTemplate(id) {
    return byId(id).content.cloneNode(true);
  }

  function field(root, name) {
    return root.querySelector('[data-field="' + name + '"]');
  }

  function setField(root, name, text) {
    const el = field(root, name);
    if (el) el.textContent = text;
    return el;
  }

  function makeId() {
    idSequence += 1;
    if (window.crypto && typeof window.crypto.randomUUID === 'function') {
      return window.crypto.randomUUID();
    }
    return 'msg-' + Date.now().toString(36) + '-' + idSequence + '-' + Math.random().toString(36).slice(2, 8);
  }

  // -------------------------------------------------------------------------
  // Normalization + formula helpers
  // -------------------------------------------------------------------------

  function normalizeSecret(input) {
    let out = '';
    for (const ch of String(input == null ? '' : input)) {
      const upper = ch.toUpperCase();
      for (const u of upper) {
        const folded = FOLD_MAP.get(u);
        if (folded) {
          out += folded;
        } else if (u >= 'A' && u <= 'Z') {
          out += u;
        }
      }
    }
    return out;
  }

  function isLetter(ch) {
    return /\p{L}/u.test(ch);
  }

  function isNumberChar(ch) {
    return /\p{N}/u.test(ch);
  }

  // Mirrors inspectWordStart in stega.go: skip leading punctuation, then read
  // the first letter or digit. Returns the code-point index and A-Z key.
  function inspectWordStart(word) {
    const chars = Array.from(word);
    for (let i = 0; i < chars.length; i += 1) {
      const ch = chars[i];
      if (isNumberChar(ch)) return { index: i, key: null };
      if (isLetter(ch)) {
        const folded = normalizeSecret(ch);
        return { index: i, key: folded.length === 1 ? folded : null };
      }
    }
    return { index: -1, key: null };
  }

  function limits() {
    return { soft: config.soft_secret_limit, max: config.max_secret_length };
  }

  function getScenarios() {
    return Array.isArray(config.scenarios) && config.scenarios.length ? config.scenarios : DEFAULT_SCENARIOS;
  }

  // -------------------------------------------------------------------------
  // State persistence
  // -------------------------------------------------------------------------

  function freshState() {
    return {
      scenario: DEFAULT_SCENARIOS[0],
      preset: DEFAULT_SCENARIOS[0],
      formula: 'first_letter',
      xray: false,
      messages: [],
    };
  }

  function saveState() {
    try {
      window.localStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch (_) {
      // Storage can be unavailable in hardened/private contexts; the app still
      // works for the current tab.
    }
  }

  function cleanTarget(value) {
    return String(value || '').toUpperCase().replace(/[^A-Z]/g, '');
  }

  function sanitizeHighlights(value) {
    if (!Array.isArray(value)) return [];
    const out = [];
    for (const h of value) {
      if (!h || typeof h !== 'object') continue;
      const wordIndex = Number(h.word_index);
      const charIndex = Number(h.char_index);
      if (!Number.isInteger(wordIndex) || !Number.isInteger(charIndex)) continue;
      if (wordIndex < 0 || charIndex < 0) continue;
      out.push({ word_index: wordIndex, char_index: charIndex });
    }
    return out;
  }

  function deriveMismatchIndices(target, cover, decoded) {
    const targetChars = Array.from(target || '');
    const decodedChars = Array.from(decoded || '');
    const words = splitWords(cover);
    const total = Math.max(targetChars.length, words.length);
    const out = [];
    for (let i = 0; i < total; i += 1) {
      if (i >= targetChars.length || i >= words.length) {
        out.push(i);
      } else if ((decodedChars[i] || '?') !== targetChars[i]) {
        out.push(i);
      }
    }
    return out;
  }

  function hydrateStoredMessage(raw) {
    if (!raw || typeof raw !== 'object') return null;
    if (raw.sender !== 'A' && raw.sender !== 'B') return null;
    if (typeof raw.cover !== 'string' || typeof raw.decoded !== 'string') return null;
    const target = cleanTarget(raw.normalized_secret || raw.secret || '');
    const cover = collapseWhitespace(raw.cover);
    const decoded = String(raw.decoded || '');
    const highlights = sanitizeHighlights(raw.highlights);
    const hasMismatchArray = Array.isArray(raw.mismatched_indices);
    let mismatches = hasMismatchArray
      ? raw.mismatched_indices.filter((n) => Number.isInteger(n) && n >= 0)
      : deriveMismatchIndices(target, cover, decoded);
    const validationOk = raw.validation_ok === true;
    if (!validationOk && mismatches.length === 0) {
      mismatches = deriveMismatchIndices(target, cover, decoded);
    }
    return {
      id: typeof raw.id === 'string' && raw.id ? raw.id : makeId(),
      sender: raw.sender,
      secret: target,
      normalized_secret: target,
      cover,
      decoded,
      validation_ok: validationOk,
      attempts: clampInt(raw.attempts, 1, 1000, 1),
      highlights,
      mismatched_indices: Array.from(new Set(mismatches)).sort((a, b) => a - b),
      formula: typeof raw.formula === 'string' && raw.formula ? raw.formula : 'first_letter',
      scenario: typeof raw.scenario === 'string' ? raw.scenario : '',
      regen_count: clampInt(raw.regen_count, 0, 1000, 0),
      created_at: Number.isFinite(raw.created_at) ? raw.created_at : Date.now(),
    };
  }

  function loadState() {
    const base = freshState();
    let raw = null;
    try {
      raw = JSON.parse(window.localStorage.getItem(STORAGE_KEY) || 'null');
    } catch (_) {
      return base;
    }
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return base;

    if (typeof raw.scenario === 'string' && raw.scenario.trim()) {
      base.scenario = collapseWhitespace(raw.scenario).slice(0, 160);
    }
    if (typeof raw.formula === 'string' && raw.formula) {
      base.formula = raw.formula;
    }
    base.xray = raw.xray === true;

    if (Array.isArray(raw.messages)) {
      const seen = new Set();
      const messages = [];
      for (const item of raw.messages.slice(-100)) {
        const msg = hydrateStoredMessage(item);
        if (!msg) continue;
        if (seen.has(msg.id)) msg.id = makeId();
        seen.add(msg.id);
        messages.push(msg);
      }
      base.messages = messages;
    }
    return base;
  }

  // -------------------------------------------------------------------------
  // Config
  // -------------------------------------------------------------------------

  function prettyFormulaLabel(id) {
    const known = FALLBACK_FORMULAS.find((f) => f.id === id);
    if (known) return known.label;
    const words = String(id).replace(/_/g, ' ').trim();
    return words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Decoding formula';
  }

  function normalizeConfig(raw) {
    const src = raw && typeof raw === 'object' ? raw : {};
    const out = { ...FALLBACK_CONFIG, ...src };

    const formulas = [];
    const seen = new Set();
    const addFormula = (id, label, description) => {
      if (typeof id !== 'string' || !id || seen.has(id)) return;
      seen.add(id);
      formulas.push({
        id,
        label: typeof label === 'string' && label.trim() ? label.trim() : prettyFormulaLabel(id),
        description: typeof description === 'string' ? description : '',
      });
    };

    if (Array.isArray(src.formulas)) {
      for (const f of src.formulas) {
        if (typeof f === 'string') addFormula(f);
        else if (f && typeof f === 'object') addFormula(f.id, f.label, f.description);
      }
    }
    if (formulas.length === 0 && Array.isArray(src.available_formulas)) {
      for (const id of src.available_formulas) addFormula(id);
    }
    if (formulas.length === 0) {
      for (const f of FALLBACK_FORMULAS) addFormula(f.id, f.label, f.description);
    }
    out.formulas = formulas;

    out.soft_secret_limit = clampInt(src.soft_secret_limit, 1, 500, 36);
    out.max_secret_length = clampInt(src.max_secret_length, out.soft_secret_limit, 1000, Math.max(64, out.soft_secret_limit));
    out.default_formula = formulas.some((f) => f.id === src.default_formula) ? src.default_formula : formulas[0].id;

    const scenarios = [];
    if (Array.isArray(src.scenarios)) {
      for (const s of src.scenarios) {
        if (typeof s !== 'string') continue;
        const clean = collapseWhitespace(s);
        if (clean && !scenarios.includes(clean)) scenarios.push(clean);
      }
    }
    out.scenarios = scenarios.length ? scenarios.slice(0, 24) : DEFAULT_SCENARIOS.slice();
    return out;
  }

  async function loadRuntimeConfig() {
    try {
      const res = await fetch('/api/config', { headers: { Accept: 'application/json' }, cache: 'no-store' });
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const data = await res.json();
      applyRuntimeConfig(data);
    } catch (_) {
      showToast('Could not load runtime config — using built-in defaults.', 'error');
      updateComposerStates();
    }
  }

  function applyRuntimeConfig(raw) {
    config = normalizeConfig(raw);

    if (!config.formulas.some((f) => f.id === state.formula)) {
      state.formula = config.default_formula;
      saveState();
    }

    populatePresets();
    populateFormulas();
    updateChatHeader();
    updateAllPreviews();
    updateComposerStates();
  }

  // -------------------------------------------------------------------------
  // Dropdowns + settings
  // -------------------------------------------------------------------------

  function populatePresets() {
    const scenarios = getScenarios();
    const fragment = document.createDocumentFragment();
    for (const scenario of scenarios) {
      const option = document.createElement('option');
      option.value = scenario;
      option.textContent = scenario;
      fragment.append(option);
    }
    const custom = document.createElement('option');
    custom.value = CUSTOM_PRESET;
    custom.textContent = 'Custom scenario…';
    fragment.append(custom);
    els.presetSelect.replaceChildren(fragment);
    syncPresetFromScenario();
  }

  function syncPresetFromScenario() {
    const scenarios = getScenarios();
    const match = scenarios.includes(state.scenario) ? state.scenario : null;
    state.preset = match || CUSTOM_PRESET;
    els.presetSelect.value = state.preset;
    els.scenarioInput.value = state.scenario;
  }

  function populateFormulas() {
    const fragment = document.createDocumentFragment();
    for (const formula of config.formulas) {
      const option = document.createElement('option');
      option.value = formula.id;
      option.textContent = formula.label;
      if (formula.description) option.title = formula.description;
      fragment.append(option);
    }
    els.formulaSelect.replaceChildren(fragment);
    els.formulaSelect.value = state.formula;
  }

  function handlePresetChange() {
    const value = els.presetSelect.value;
    if (value === CUSTOM_PRESET) {
      state.preset = CUSTOM_PRESET;
      els.scenarioInput.focus();
      els.scenarioInput.select();
      return;
    }
    state.scenario = value;
    state.preset = value;
    els.scenarioInput.value = value;
    saveState();
    updateChatHeader();
  }

  function handleScenarioInput() {
    state.scenario = els.scenarioInput.value;
    const scenarios = getScenarios();
    const match = scenarios.includes(state.scenario) ? state.scenario : CUSTOM_PRESET;
    state.preset = match;
    els.presetSelect.value = match;
    saveState();
    updateChatHeader();
  }

  function handleScenarioBlur() {
    const trimmed = collapseWhitespace(els.scenarioInput.value);
    if (trimmed) {
      els.scenarioInput.value = trimmed;
      state.scenario = trimmed;
    } else {
      state.scenario = '';
    }
    const scenarios = getScenarios();
    state.preset = scenarios.includes(state.scenario) ? state.scenario : CUSTOM_PRESET;
    els.presetSelect.value = state.preset;
    saveState();
    updateChatHeader();
  }

  function handleFormulaChange() {
    state.formula = els.formulaSelect.value;
    saveState();
  }

  function applyXrayUI() {
    els.xrayToggle.setAttribute('aria-checked', String(state.xray));
    els.xrayState.textContent = state.xray ? 'On' : 'Off';
  }

  function setXray(on) {
    state.xray = Boolean(on);
    applyXrayUI();
    saveState();
    renderFeed();
  }

  function updateChatHeader() {
    const scenario = collapseWhitespace(state.scenario);
    els.chatSubtitle.textContent = scenario || 'No cover scenario set';
    const count = state.messages.length;
    els.messageCount.textContent = count + ' ' + pluralize(count, 'msg', 'msgs');
  }

  // -------------------------------------------------------------------------
  // Composer previews + busy state
  // -------------------------------------------------------------------------

  function updatePreview(side) {
    const textarea = side === 'A' ? els.secretA : els.secretB;
    const preview = side === 'A' ? els.normalizedA : els.normalizedB;
    const counter = side === 'A' ? els.counterA : els.counterB;
    const { soft, max } = limits();
    const raw = textarea.value;
    const normalized = normalizeSecret(raw);

    counter.textContent = normalized.length + ' / ' + soft;
    counter.classList.toggle('is-warn', normalized.length > soft && normalized.length <= max);
    counter.classList.toggle('is-over', normalized.length > max);
    counter.title = 'Normalized letters: ' + normalized.length + ' (soft cap ' + soft + ', max ' + max + ')';

    preview.classList.remove('is-warn', 'is-over');
    preview.replaceChildren();
    const strong = document.createElement('strong');

    if (!normalized) {
      if (raw.trim()) {
        preview.classList.add('is-warn');
        preview.append('No letters to hide ');
        strong.textContent = 'add A–Z';
      } else {
        preview.append('Will hide ');
        strong.textContent = '—';
      }
    } else if (normalized.length > max) {
      preview.classList.add('is-over');
      preview.append('Too long: ');
      strong.textContent = (normalized.length - max) + ' letters over limit';
    } else if (normalized.length > soft) {
      preview.classList.add('is-warn');
      preview.append('Long secret (more retries) ');
      strong.textContent = spaced(normalized);
    } else {
      preview.append('Will hide ');
      strong.textContent = spaced(normalized);
    }
    preview.append(strong);
  }

  function updateAllPreviews() {
    updatePreview('A');
    updatePreview('B');
  }

  function updateComposerStates() {
    const { max } = limits();
    for (const side of ['A', 'B']) {
      const textarea = side === 'A' ? els.secretA : els.secretB;
      const button = side === 'A' ? els.sendA : els.sendB;
      const label = side === 'A' ? els.sendLabelA : els.sendLabelB;
      const length = normalizeSecret(textarea.value).length;
      const isSending = Boolean(busy && busy.kind === 'send' && busy.sender === side);

      button.disabled = Boolean(busy) || length === 0 || length > max;
      button.classList.toggle('is-loading', isSending);
      button.setAttribute('aria-busy', String(isSending));
      label.textContent = isSending ? 'Sending…' : 'Send as ' + side;
    }
  }

  // -------------------------------------------------------------------------
  // API
  // -------------------------------------------------------------------------

  async function apiGenerate(payload) {
    let res;
    try {
      res = await fetch('/api/generate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify(payload),
      });
    } catch (_) {
      throw new Error('Could not reach the StegaChat server. Is it still running?');
    }

    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch (_) {
      data = null;
    }

    if (!res.ok) {
      const message = data && typeof data.error === 'string' && data.error.trim()
        ? data.error.trim()
        : 'The server returned HTTP ' + res.status + '.';
      throw new Error(message);
    }
    if (!data || typeof data !== 'object') {
      throw new Error('The server returned an unexpected response.');
    }
    return data;
  }

  function createMessageFromResponse(sender, data, extra) {
    const target = normalizeSecret(String(data.normalized_secret || extra.normalizedFallback || ''));
    const cover = collapseWhitespace(typeof data.cover === 'string' ? data.cover : '');
    const decoded = typeof data.decoded === 'string' ? data.decoded : '';
    const highlights = sanitizeHighlights(data.highlights);
    const hasMismatchArray = Array.isArray(data.mismatched_indices);
    let mismatches = hasMismatchArray
      ? data.mismatched_indices.filter((n) => Number.isInteger(n) && n >= 0)
      : deriveMismatchIndices(target, cover, decoded);
    const validationOk = data.validation_ok === true;
    if (!validationOk && mismatches.length === 0) {
      mismatches = deriveMismatchIndices(target, cover, decoded);
    }
    return {
      id: makeId(),
      sender,
      secret: target,
      normalized_secret: target,
      cover,
      decoded,
      validation_ok: validationOk,
      attempts: clampInt(data.attempts, 1, 1000, 1),
      highlights,
      mismatched_indices: Array.from(new Set(mismatches)).sort((a, b) => a - b),
      formula: extra.formula,
      scenario: extra.scenario,
      regen_count: 0,
      created_at: Date.now(),
    };
  }

  // -------------------------------------------------------------------------
  // Rendering — feed
  // -------------------------------------------------------------------------

  function renderFeed(options = {}) {
    const { scrollBottom = false, newId = null } = options;
    const feed = els.feed;
    const prevTop = feed.scrollTop;
    feed.replaceChildren();

    if (state.messages.length === 0 && !busy) {
      feed.append(cloneTemplate('tpl-empty'));
    } else {
      state.messages.forEach((msg, idx) => {
        const el = buildMessageEl(msg, idx);
        if (newId && msg.id === newId) el.classList.add('is-new');
        feed.append(el);
      });
      if (busy && busy.kind === 'send') {
        feed.append(buildTypingEl(busy.sender));
      }
    }

    if (scrollBottom) {
      feed.scrollTop = feed.scrollHeight;
      window.requestAnimationFrame(() => {
        feed.scrollTop = feed.scrollHeight;
      });
    } else {
      feed.scrollTop = prevTop;
    }
  }

  function buildMessageEl(msg, idx) {
    const fragment = cloneTemplate('tpl-message');
    const article = fragment.querySelector('.message');
    const senderClass = 'message-' + msg.sender.toLowerCase();
    const regenerating = Boolean(busy && busy.kind === 'regenerate' && busy.id === msg.id);
    article.classList.add(senderClass);
    article.dataset.id = msg.id;
    if (regenerating) article.classList.add('is-regenerating');

    setField(article, 'sender', 'Person ' + msg.sender);
    setField(article, 'index', '#' + (idx + 1));

    const regenBtn = article.querySelector('.regen-btn');
    regenBtn.dataset.action = 'regenerate';
    regenBtn.disabled = Boolean(busy);
    regenBtn.textContent = regenerating ? '…' : '↻';
    regenBtn.title = regenerating ? 'Rewriting…' : 'Regenerate this message';
    regenBtn.setAttribute(
      'aria-label',
      (regenerating ? 'Rewriting message ' : 'Regenerate message ') + (idx + 1) + ' from Person ' + msg.sender
    );

    const coverEl = field(article, 'cover');
    if (msg.cover) {
      coverEl.replaceChildren(buildCoverFragment(msg));
    } else {
      coverEl.textContent = '…';
      coverEl.classList.add('is-empty');
    }

    const progressEl = field(article, 'progress');
    progressEl.hidden = !regenerating;

    const proofEl = field(article, 'proof');
    const showProof = state.xray && msg.validation_ok === true && !regenerating;
    proofEl.hidden = !showProof;
    proofEl.textContent = showProof ? 'Decodes to: ' + spaced(msg.normalized_secret) : '';

    const warningEl = field(article, 'warning');
    const showWarning = msg.validation_ok !== true;
    warningEl.hidden = !showWarning;
    warningEl.textContent = showWarning ? 'Cover mismatch. ' + mismatchDetail(msg) : '';

    return article;
  }

  function mismatchDetail(msg) {
    const target = Array.from(msg.normalized_secret || '');
    const decoded = Array.from(msg.decoded || '');
    const words = splitWords(msg.cover);
    const parts = [];

    if (words.length !== target.length) {
      parts.push(
        'cover has ' + words.length + ' ' + pluralize(words.length, 'word') + ' instead of ' + target.length
      );
    }
    let wrong = 0;
    for (let i = 0; i < target.length; i += 1) {
      if ((decoded[i] || '?') !== target[i]) wrong += 1;
    }
    if (wrong > 0) {
      parts.push(wrong + ' of ' + target.length + ' ' + pluralize(target.length, 'letter') + ' off');
    }
    if (parts.length === 0) parts.push('the validator rejected this output');

    return (
      'Expected ' + (target.join('') || '—') + ' (' + target.length + ' ' + pluralize(target.length, 'word') +
      '); this cover decodes to ' + (msg.decoded || '—') + ' — ' + parts.join(', ') +
      '. Affected letters are flagged in red when X-Ray is on.'
    );
  }

  function buildCoverFragment(msg) {
    const fragment = document.createDocumentFragment();
    const words = splitWords(msg.cover);
    if (words.length === 0) return fragment;

    const target = Array.from(msg.normalized_secret || '');
    const decoded = Array.from(msg.decoded || '');
    const mismatchSet = new Set(Array.isArray(msg.mismatched_indices) ? msg.mismatched_indices : []);
    const highlightMap = new Map();
    for (const h of msg.highlights || []) {
      if (h && Number.isInteger(h.word_index) && Number.isInteger(h.char_index)) {
        highlightMap.set(h.word_index, h.char_index);
      }
    }

    words.forEach((word, wordIndex) => {
      if (wordIndex > 0) fragment.append(document.createTextNode(' '));
      const chars = Array.from(word);

      let charIndex = highlightMap.has(wordIndex) ? highlightMap.get(wordIndex) : -1;
      if (charIndex < 0) {
        const inspected = inspectWordStart(word);
        if (inspected.index >= 0) charIndex = inspected.index;
      }

      let isMismatch = mismatchSet.has(wordIndex) || wordIndex >= target.length;
      if (!isMismatch && wordIndex < target.length) {
        if ((decoded[wordIndex] || '?') !== target[wordIndex]) isMismatch = true;
      }

      const span = document.createElement('span');
      span.className = 'word';

      if (!state.xray || charIndex < 0 || charIndex >= chars.length) {
        if (state.xray && charIndex < 0) span.classList.add('word-no-letter');
        span.textContent = word;
        fragment.append(span);
        return;
      }

      if (charIndex > 0) {
        span.append(document.createTextNode(chars.slice(0, charIndex).join('')));
      }
      const mark = document.createElement('mark');
      mark.className = 'xray-char ' + (isMismatch ? 'xray-miss' : 'xray-hit');
      mark.textContent = chars[charIndex];
      if (isMismatch) {
        mark.title = wordIndex < target.length
          ? 'Mismatch — expected ' + target[wordIndex]
          : 'Extra word — no payload letter expected here';
      } else {
        mark.title = 'Encoded letter — ' + target[wordIndex];
      }
      span.append(mark);
      if (charIndex + 1 < chars.length) {
        span.append(document.createTextNode(chars.slice(charIndex + 1).join('')));
      }
      fragment.append(span);
    });

    return fragment;
  }

  function buildTypingEl(sender) {
    const fragment = cloneTemplate('tpl-typing');
    const article = fragment.querySelector('.message');
    article.classList.add('message-' + sender.toLowerCase());
    setField(article, 'sender', 'Person ' + sender);
    setField(article, 'typing-label', 'Person ' + sender + ' is writing…');
    return article;
  }

  // -------------------------------------------------------------------------
  // Rendering — secret logs
  // -------------------------------------------------------------------------

  function renderLogs() {
    renderLogList(els.logA);
    renderLogList(els.logB);
  }

  function renderLogList(listEl) {
    const wasAtBottom = listEl.scrollHeight - listEl.scrollTop - listEl.clientHeight < 28;
    const prevTop = listEl.scrollTop;
    listEl.replaceChildren();

    if (state.messages.length === 0) {
      const empty = document.createElement('li');
      empty.className = 'log-empty';
      empty.textContent = 'No secrets yet.';
      listEl.append(empty);
    } else {
      state.messages.forEach((msg, idx) => {
        listEl.append(buildLogItem(msg, idx));
      });
    }

    if (state.messages.length === 0) {
      listEl.scrollTop = 0;
    } else if (wasAtBottom) {
      listEl.scrollTop = listEl.scrollHeight;
    } else {
      listEl.scrollTop = Math.min(prevTop, listEl.scrollHeight);
    }
  }

  function buildLogItem(msg, idx) {
    const fragment = cloneTemplate('tpl-log');
    const item = fragment.querySelector('.log-item');
    const valid = msg.validation_ok === true;

    setField(item, 'index', '#' + (idx + 1) + ' · Person ' + msg.sender);

    const status = setField(item, 'status', valid ? '✓ exact' : '! mismatch');
    if (!valid) status.classList.add('is-warn');

    setField(item, 'secret', msg.normalized_secret);

    const sub = setField(item, 'sub', '');
    if (valid) {
      sub.textContent = 'Cover verified' + (msg.attempts > 1 ? ' · ' + msg.attempts + ' attempts' : '');
    } else {
      sub.classList.add('is-warn');
      sub.textContent = 'Intended secret · cover decoded as ' + (msg.decoded || '—');
    }
    return item;
  }

  // -------------------------------------------------------------------------
  // Toasts
  // -------------------------------------------------------------------------

  function showToast(message, tone = 'info') {
    if (!els || !els.toastRegion) return;
    const text = String(message == null ? '' : message).trim();
    if (!text) return;
    const safeTone = Object.prototype.hasOwnProperty.call(TOAST_TTL, tone) ? tone : 'info';

    const fragment = cloneTemplate('tpl-toast');
    const toast = fragment.querySelector('.toast');
    toast.classList.add('toast-' + safeTone);
    toast.setAttribute('role', safeTone === 'error' ? 'alert' : 'status');
    setField(toast, 'text', text);
    els.toastRegion.append(toast);

    while (els.toastRegion.children.length > 3) {
      els.toastRegion.firstElementChild.remove();
    }

    window.setTimeout(() => {
      toast.classList.add('is-leaving');
      window.setTimeout(() => toast.remove(), 240);
    }, TOAST_TTL[safeTone]);
  }

  // -------------------------------------------------------------------------
  // Actions
  // -------------------------------------------------------------------------

  function renderAll(options = {}) {
    updateChatHeader();
    applyXrayUI();
    renderFeed(options);
    renderLogs();
    updateComposerStates();
  }

  async function sendSecret(side) {
    if (busy) return;
    const textarea = side === 'A' ? els.secretA : els.secretB;
    const rawSnapshot = textarea.value;
    const normalized = normalizeSecret(rawSnapshot);
    const scenario = collapseWhitespace(state.scenario);
    const { max } = limits();

    if (!scenario) {
      showToast('Add a cover scenario before sending.', 'error');
      els.scenarioInput.focus();
      return;
    }
    if (!normalized) {
      showToast('A secret needs at least one letter from A to Z.', 'error');
      textarea.focus();
      return;
    }
    if (normalized.length > max) {
      showToast(
        'That secret has ' + normalized.length + ' letters after normalization — the limit is ' + max + '.',
        'error'
      );
      textarea.focus();
      return;
    }

    const formula = state.formula;
    const history = state.messages.map((m) => ({ sender: m.sender, cover: m.cover }));

    busy = { kind: 'send', sender: side };
    renderFeed({ scrollBottom: true });
    updateComposerStates();

    try {
      const data = await apiGenerate({
        sender: side,
        secret: rawSnapshot,
        scenario,
        formula,
        history,
        variation: 0,
      });
      const message = createMessageFromResponse(side, data, {
        formula,
        scenario,
        normalizedFallback: normalized,
      });
      state.messages.push(message);
      saveState();
      busy = null;

      if (textarea.value === rawSnapshot) textarea.value = '';
      updatePreview(side);
      renderAll({ scrollBottom: true, newId: message.id });

      if (!message.validation_ok) {
        showToast('Cover generated, but validation found mismatches — marked in red.', 'warn');
      }
    } catch (err) {
      busy = null;
      renderAll();
      showToast(errorMessage(err, 'Could not generate a cover message.'), 'error');
      if (document.activeElement === document.body || document.activeElement === null) {
        textarea.focus();
      }
    }
  }

  async function regenerateMessage(id) {
    if (busy) return;
    const idx = state.messages.findIndex((m) => m.id === id);
    if (idx < 0) return;

    const target = state.messages[idx];
    const scenario = collapseWhitespace(state.scenario) || target.scenario || getScenarios()[0];
    const history = state.messages.slice(0, idx).map((m) => ({ sender: m.sender, cover: m.cover }));
    const formula = target.formula || state.formula;
    const variation = Math.min(1000, clampInt(target.regen_count, 0, 1000, 0) + 1);

    busy = { kind: 'regenerate', id };
    updateComposerStates();
    renderFeed();

    try {
      const data = await apiGenerate({
        sender: target.sender,
        secret: target.secret,
        scenario,
        formula,
        history,
        variation,
      });
      const regenerated = createMessageFromResponse(target.sender, data, {
        formula,
        scenario,
        normalizedFallback: target.secret,
      });
      const currentIdx = state.messages.findIndex((m) => m.id === id);
      if (currentIdx >= 0) {
        state.messages[currentIdx] = {
          ...regenerated,
          id: target.id,
          created_at: target.created_at,
          regen_count: variation,
        };
      }
      saveState();
      busy = null;
      renderAll({ newId: id });

      if (regenerated.validation_ok) {
        showToast('Cover message regenerated — history and secret are unchanged.', 'success');
      } else {
        showToast('Regenerated, but validation found mismatches — check the warning.', 'warn');
      }
    } catch (err) {
      busy = null;
      renderAll();
      showToast(errorMessage(err, 'Could not regenerate that message.'), 'error');
    }
  }

  function errorMessage(err, fallback) {
    if (err && typeof err.message === 'string' && err.message.trim()) return err.message.trim();
    return fallback;
  }

  // -------------------------------------------------------------------------
  // Wiring
  // -------------------------------------------------------------------------

  function cacheElements() {
    els = {
      presetSelect: byId('preset-select'),
      scenarioInput: byId('scenario-input'),
      formulaSelect: byId('formula-select'),
      xrayToggle: byId('xray-toggle'),
      xrayState: byId('xray-state'),
      chatSubtitle: byId('chat-subtitle'),
      messageCount: byId('message-count'),
      feed: byId('feed'),
      secretA: byId('secret-a'),
      normalizedA: byId('normalized-a'),
      counterA: byId('counter-a'),
      sendA: byId('send-a'),
      sendLabelA: byId('send-label-a'),
      logA: byId('log-a'),
      secretB: byId('secret-b'),
      normalizedB: byId('normalized-b'),
      counterB: byId('counter-b'),
      sendB: byId('send-b'),
      sendLabelB: byId('send-label-b'),
      logB: byId('log-b'),
      toastRegion: byId('toast-region'),
    };
  }

  function bindEvents() {
    els.presetSelect.addEventListener('change', handlePresetChange);
    els.scenarioInput.addEventListener('input', handleScenarioInput);
    els.scenarioInput.addEventListener('blur', handleScenarioBlur);
    els.formulaSelect.addEventListener('change', handleFormulaChange);
    els.xrayToggle.addEventListener('click', () => setXray(!state.xray));

    const sides = [
      { side: 'A', textarea: els.secretA, button: els.sendA },
      { side: 'B', textarea: els.secretB, button: els.sendB },
    ];
    for (const { side, textarea, button } of sides) {
      textarea.addEventListener('input', () => {
        updatePreview(side);
        updateComposerStates();
      });
      textarea.addEventListener('keydown', (event) => {
        if (event.key === 'Enter' && (event.ctrlKey || event.metaKey) && !event.isComposing) {
          event.preventDefault();
          sendSecret(side);
        }
      });
      button.addEventListener('click', () => sendSecret(side));
    }

    els.feed.addEventListener('click', (event) => {
      if (!(event.target instanceof Element)) return;
      const button = event.target.closest('[data-action="regenerate"]');
      if (!button) return;
      const article = button.closest('.message');
      if (article && article.dataset.id) regenerateMessage(article.dataset.id);
    });
  }

  function init() {
    cacheElements();
    state = loadState();
    config = normalizeConfig(FALLBACK_CONFIG);

    if (!config.formulas.some((f) => f.id === state.formula)) {
      state.formula = config.default_formula;
    }

    populatePresets();
    populateFormulas();
    applyXrayUI();
    bindEvents();
    renderAll({ scrollBottom: state.messages.length > 0 });
    updateAllPreviews();
    updateComposerStates();

    loadRuntimeConfig();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init, { once: true });
  } else {
    init();
  }
})();
