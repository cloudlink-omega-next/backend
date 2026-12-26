/*
 * CML (CloudLink Mod Loader) - 运行时 mod 加载器
 * 由后端在返回游戏 index.html 时内存注入，磁盘上的游戏包不会被修改。
 * Mod 存放在 /hosted/mods/<gameId>/ 下，进入游戏时按需拉取。
 *
 * 调试参数：
 *   ?cml=debug  打开 CML Console 并输出详细日志
 *   ?cml=off    完全禁用加载器
 */
(function () {
  'use strict';

  if (window.CML) return;

  var API_VERSION = '1.1';

  // 可通过 CML.hasFeature(name) 检测当前加载器支持的能力
  var FEATURES = [
    'hooks', 'variables', 'targets', 'frames', 'wait', 'every',
    'css', 'storage', 'buttons', 'toast', 'console', 'patches', 'mod-assets',
    'runtime-events', 'broadcast', 'target-click', 'project-stop',
    'watch-variable', 'audio', 'images', 'patches-advanced', 'settings'
  ];

  var qs = new URLSearchParams(location.search);
  var CML_PARAM = qs.get('cml');
  if (CML_PARAM === 'off') {
    console.log('[CML] disabled by ?cml=off');
    return;
  }
  var DEBUG = CML_PARAM === 'debug';

  var parts = location.pathname.split('/');
  var gi = parts.indexOf('projects_public');
  if (gi === -1) gi = parts.indexOf('projects_private');
  var GAME_ID = gi !== -1 ? parts[gi + 1] : 'unknown';

  var HOOKS = { beforeProjectLoad: [], afterProjectLoad: [], gameStart: [] };
  var GLOBAL_PATCHES = [];
  var LOG_LIMIT = 1000;

  var state = {
    gameId: GAME_ID,
    mods: [],
    errors: [],
    patches: 0,
    started: false,
    logs: [],
    project: null,
    consoleOpen: false
  };

  /* ------------------------------------------------------------------ *
   * 基础工具
   * ------------------------------------------------------------------ */

  function pad(n, len) {
    var s = String(n);
    while (s.length < (len || 2)) s = '0' + s;
    return s;
  }

  function timestamp() {
    var d = new Date();
    return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()) + '.' + pad(d.getMilliseconds(), 3);
  }

  function stringify(value) {
    if (value === null) return 'null';
    if (value === undefined) return 'undefined';
    if (typeof value === 'string') return value;
    if (value instanceof Error) return value.stack || (value.name + ': ' + value.message);
    if (typeof value === 'object') {
      try {
        var text = JSON.stringify(value);
        if (!text) return String(value);
        return text.length > 500 ? text.slice(0, 500) + '…' : text;
      } catch (e) {
        return String(value);
      }
    }
    return String(value);
  }

  function toArray(args) {
    if (!args) return [];
    if (Object.prototype.toString.call(args) === '[object Arguments]') {
      return Array.prototype.slice.call(args);
    }
    return Array.isArray(args) ? args : [args];
  }

  function resolveURL(base, path) {
    var baseHref = new URL(base || '/', location.origin).href;
    if (!path) return baseHref;
    if (/^(https?:|data:|blob:)/i.test(path)) return path;
    return new URL(path, baseHref).href;
  }

  function getVM() {
    return (window.scaffolding && window.scaffolding.vm) || window.vm || null;
  }

  function getRuntime() {
    var vm = getVM();
    return vm && vm.runtime ? vm.runtime : null;
  }

  function eachTarget(callback) {
    var runtime = getRuntime();
    if (!runtime || !runtime.targets) return false;
    for (var i = 0; i < runtime.targets.length; i++) {
      if (callback(runtime.targets[i]) === false) return true;
    }
    return true;
  }

  /* ------------------------------------------------------------------ *
   * 日志与 CML Console
   * ------------------------------------------------------------------ */

  var consoleUI = { root: null, body: null, meta: null };

  function echo(level, source, text) {
    var fn = level === 'debug' ? console.debug
      : level === 'warn' ? console.warn
        : level === 'error' ? console.error
          : console.log;
    fn.call(console, '[CML][' + source + '] ' + text);
  }

  function record(level, source, args) {
    var entry = {
      time: timestamp(),
      level: level,
      source: source || 'loader',
      text: toArray(args).map(stringify).join(' ')
    };
    state.logs.push(entry);
    if (state.logs.length > LOG_LIMIT) {
      state.logs.splice(0, state.logs.length - LOG_LIMIT);
    }
    echo(level, entry.source, entry.text);
    if (state.consoleOpen && consoleUI.body) {
      appendRow(entry);
      scrollBottom();
    }
    return entry;
  }

  function levelColor(level) {
    if (level === 'error') return '#ff6b6b';
    if (level === 'warn') return '#e3b341';
    if (level === 'debug') return '#8b949e';
    return '#4cbf56';
  }

  function makeCell(text, color, width) {
    var el = document.createElement('span');
    el.textContent = text;
    el.style.color = color;
    if (width) {
      el.style.flex = '0 0 ' + width;
      el.style.width = width;
    }
    return el;
  }

  function appendRow(entry) {
    if (!consoleUI.body) return;
    var row = document.createElement('div');
    row.style.cssText = 'display:flex;gap:8px;padding:2px 0;border-bottom:1px solid rgba(255,255,255,.04);';

    row.appendChild(makeCell(entry.time, '#8b949e', '76px'));
    row.appendChild(makeCell(entry.level.toUpperCase(), levelColor(entry.level), '40px'));

    var source = makeCell(entry.source, '#79c0ff', '96px');
    source.style.overflow = 'hidden';
    source.style.textOverflow = 'ellipsis';
    source.style.whiteSpace = 'nowrap';
    source.title = entry.source;
    row.appendChild(source);

    var text = makeCell(entry.text, '#c9d1d9', '');
    text.style.flex = '1';
    text.style.whiteSpace = 'pre-wrap';
    text.style.wordBreak = 'break-word';
    row.appendChild(text);

    consoleUI.body.appendChild(row);
  }

  function scrollBottom() {
    if (consoleUI.body) consoleUI.body.scrollTop = consoleUI.body.scrollHeight;
  }

  function updateConsoleMeta() {
    if (!consoleUI.meta) return;
    consoleUI.meta.textContent = 'v' + API_VERSION + ' · ' + state.mods.length + ' mod(s) · ' +
      state.errors.length + ' error(s)';
  }

  function renderAllLogs() {
    if (!consoleUI.body) return;
    consoleUI.body.textContent = '';
    state.logs.forEach(appendRow);
    scrollBottom();
  }

  function createButton(label, title, handler) {
    var btn = document.createElement('button');
    btn.type = 'button';
    btn.textContent = label;
    btn.title = title || label;
    btn.style.cssText = 'background:#21262d;color:#c9d1d9;border:1px solid #30363d;border-radius:6px;' +
      'padding:2px 8px;font:11px/1.6 monospace;cursor:pointer;';
    btn.addEventListener('click', function (e) {
      e.preventDefault();
      e.stopPropagation();
      handler();
    });
    return btn;
  }

  function ensureConsole() {
    if (consoleUI.root) return consoleUI.root;
    if (!document.body) return null;

    var root = document.createElement('div');
    root.id = 'cml-console';
    root.style.cssText = 'position:fixed;right:12px;bottom:12px;z-index:2147483647;' +
      'width:min(600px,calc(100vw - 24px));height:340px;max-height:65vh;display:none;' +
      'flex-direction:column;background:#0d1117;color:#c9d1d9;border:1px solid #30363d;' +
      'border-radius:10px;box-shadow:0 12px 32px rgba(0,0,0,.45);overflow:hidden;' +
      'font:12px/1.5 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;';

    var header = document.createElement('div');
    header.style.cssText = 'display:flex;align-items:center;gap:8px;padding:7px 10px;' +
      'background:#161b22;border-bottom:1px solid #30363d;flex:0 0 auto;';

    var title = document.createElement('strong');
    title.textContent = 'CML Console';
    title.style.cssText = 'color:#4cbf56;font-size:12px;';
    header.appendChild(title);

    var meta = document.createElement('span');
    meta.style.cssText = 'color:#8b949e;font-size:11px;flex:1;';
    header.appendChild(meta);

    header.appendChild(createButton('清空', '清空日志', clearLogs));
    header.appendChild(createButton('复制', '复制全部日志', copyLogs));
    header.appendChild(createButton('×', '关闭控制台', closeConsole));
    root.appendChild(header);

    var body = document.createElement('div');
    body.style.cssText = 'flex:1;overflow:auto;padding:6px 10px;background:#0d1117;';
    root.appendChild(body);

    var footer = document.createElement('div');
    footer.style.cssText = 'display:flex;gap:8px;padding:5px 10px;background:#161b22;' +
      'border-top:1px solid #30363d;color:#8b949e;font-size:10px;flex:0 0 auto;';
    var info = document.createElement('span');
    info.textContent = 'game: ' + GAME_ID;
    info.style.flex = '1';
    footer.appendChild(info);
    var hint = document.createElement('span');
    hint.textContent = 'CML_API v' + API_VERSION + (DEBUG ? ' · debug' : '');
    footer.appendChild(hint);
    root.appendChild(footer);

    document.body.appendChild(root);
    consoleUI.root = root;
    consoleUI.body = body;
    consoleUI.meta = meta;
    updateConsoleMeta();
    return root;
  }

  function openConsole() {
    if (!ensureConsole()) return false;
    renderAllLogs();
    consoleUI.root.style.display = 'flex';
    consoleOpenSync(true);
    return true;
  }

  function closeConsole() {
    if (consoleUI.root) consoleUI.root.style.display = 'none';
    consoleOpenSync(false);
  }

  function toggleConsole() {
    if (state.consoleOpen) closeConsole();
    else openConsole();
  }

  function consoleOpenSync(open) {
    state.consoleOpen = open;
    if (open) {
      var badge = document.getElementById('cml-badge');
      if (badge) badge.style.display = 'none';
      updateConsoleMeta();
    } else {
      refreshBadge();
    }
  }

  function clearLogs() {
    state.logs.length = 0;
    if (consoleUI.body) consoleUI.body.textContent = '';
  }

  function copyLogs() {
    var text = state.logs.map(function (entry) {
      return entry.time + ' ' + entry.level.toUpperCase() + ' [' + entry.source + '] ' + entry.text;
    }).join('\n');

    function fallback() {
      var area = document.createElement('textarea');
      area.value = text;
      area.style.cssText = 'position:fixed;top:-1000px;left:-1000px;';
      document.body.appendChild(area);
      area.select();
      try {
        document.execCommand('copy');
        record('info', 'console', '日志已复制到剪贴板');
      } catch (e) {
        record('warn', 'console', '复制失败，请手动选择日志');
      }
      document.body.removeChild(area);
    }

    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () {
        record('info', 'console', '日志已复制到剪贴板');
      }).catch(fallback);
    } else {
      fallback();
    }
  }

  function toast(msg) {
    if (!document.body) return;
    var el = document.createElement('div');
    el.style.cssText = 'position:fixed;left:50%;bottom:24px;transform:translateX(-50%);' +
      'z-index:2147483647;background:rgba(20,20,20,.92);color:#fff;font:13px sans-serif;' +
      'padding:8px 14px;border-radius:999px;pointer-events:none;transition:opacity .4s;';
    el.textContent = msg;
    document.body.appendChild(el);
    setTimeout(function () { el.style.opacity = '0'; }, 2600);
    setTimeout(function () { if (el.parentNode) el.parentNode.removeChild(el); }, 3200);
  }

  function refreshBadge() {
    if (!document.body) return;
    if (!DEBUG && !state.mods.length && !state.errors.length) return;

    var el = document.getElementById('cml-badge');
    if (!el) {
      el = document.createElement('button');
      el.id = 'cml-badge';
      el.type = 'button';
      el.title = '打开 CML Console';
      el.style.cssText = 'position:fixed;top:8px;right:8px;z-index:2147483647;' +
        'background:rgba(0,0,0,.72);color:#4cbf56;font:11px/1.45 monospace;text-align:left;' +
        'padding:5px 9px;border:1px solid rgba(76,191,86,.55);border-radius:7px;' +
        'pointer-events:auto;cursor:pointer;white-space:pre;opacity:.9;';
      el.addEventListener('click', toggleConsole);
      document.body.appendChild(el);
    }

    var lines = ['CML v' + API_VERSION + ' | ' + state.mods.length + ' mod(s)'];
    state.mods.forEach(function (mod) { lines.push('+ ' + mod.name); });
    if (state.errors.length) lines.push('! ' + state.errors.length + ' error(s)');
    if (!state.consoleOpen) lines.push('点击打开控制台');
    el.textContent = lines.join('\n');
    el.style.display = state.consoleOpen ? 'none' : 'block';
    updateConsoleMeta();
  }

  /* ------------------------------------------------------------------ *
   * 事件 / 钩子
   * ------------------------------------------------------------------ */

  function on(name, fn) {
    if (!HOOKS[name]) HOOKS[name] = [];
    HOOKS[name].push(fn);
    return CML;
  }

  function off(name, fn) {
    var list = HOOKS[name];
    if (!list) return CML;
    if (!fn) {
      HOOKS[name] = [];
      return CML;
    }
    var idx = list.indexOf(fn);
    if (idx !== -1) list.splice(idx, 1);
    return CML;
  }

  function once(name, fn) {
    function wrapper(arg) {
      off(name, wrapper);
      return fn(arg);
    }
    return on(name, wrapper);
  }

  function runHooks(name, arg) {
    var list = (HOOKS[name] || []).slice();
    state.mods.forEach(function (mod) {
      if (mod.hooks && mod.hooks[name]) list = list.concat(mod.hooks[name]);
    });
    if (!list.length) return Promise.resolve();
    return Promise.all(list.map(function (fn) {
      return Promise.resolve()
        .then(function () { return fn(arg); })
        .catch(function (e) {
          record('error', 'hooks', ['钩子 ' + name + ' 执行失败: ' + stringify(e)]);
        });
    }));
  }

  function emit(name, payload) {
    return runHooks(name, payload);
  }

  /* ------------------------------------------------------------------ *
   * 运行时访问
   * ------------------------------------------------------------------ */

  function getVariable(targetName, name) {
    var value;
    eachTarget(function (target) {
      var targetLabel = target.getName ? target.getName() : target.name;
      if (targetName && targetLabel !== targetName) return;
      var variable = target.lookupVariableByNameAndType ? target.lookupVariableByNameAndType(name, '') : null;
      if (variable) {
        value = variable.value;
        return false;
      }
      return undefined;
    });
    return value;
  }

  function setVariable(targetName, name, value) {
    var ok = false;
    eachTarget(function (target) {
      var targetLabel = target.getName ? target.getName() : target.name;
      if (targetName && targetLabel !== targetName) return;
      var variable = target.lookupVariableByNameAndType ? target.lookupVariableByNameAndType(name, '') : null;
      if (variable) {
        variable.value = value;
        ok = true;
        return false;
      }
      return undefined;
    });
    return ok;
  }

  function hasVariable(targetName, name) {
    var found = false;
    eachTarget(function (target) {
      var targetLabel = target.getName ? target.getName() : target.name;
      if (targetName && targetLabel !== targetName) return;
      if (target.lookupVariableByNameAndType && target.lookupVariableByNameAndType(name, '')) {
        found = true;
        return false;
      }
      return undefined;
    });
    return found;
  }

  function listVariables(targetName) {
    var result = [];
    eachTarget(function (target) {
      var targetLabel = target.getName ? target.getName() : target.name;
      if (targetName && targetLabel !== targetName) return;
      var variables = target.variables || {};
      Object.keys(variables).forEach(function (id) {
        var variable = variables[id];
        if (variable) {
          result.push({ target: targetLabel, name: variable[0], value: variable[1] });
        }
      });
      return undefined;
    });
    return result;
  }

  function getTargets() {
    var names = [];
    eachTarget(function (target) {
      names.push(target.getName ? target.getName() : target.name);
      return undefined;
    });
    return names;
  }

  function getTarget(name) {
    var found = null;
    eachTarget(function (target) {
      var label = target.getName ? target.getName() : target.name;
      if (label === name) {
        found = target;
        return false;
      }
      return undefined;
    });
    return found;
  }

  function getStage() {
    var runtime = getRuntime();
    if (!runtime) return null;
    if (runtime.getTargetForStage) return runtime.getTargetForStage();
    var stage = null;
    eachTarget(function (target) {
      if (target.isStage) {
        stage = target;
        return false;
      }
      return undefined;
    });
    return stage;
  }

  function waitFor(condition, timeout, interval) {
    timeout = timeout || 10000;
    interval = interval || 100;
    return new Promise(function (resolve, reject) {
      var started = Date.now();
      (function check() {
        var value;
        try {
          value = condition();
        } catch (e) {
          reject(e);
          return;
        }
        if (value) {
          resolve(value);
          return;
        }
        if (Date.now() - started >= timeout) {
          reject(new Error('waitFor timeout after ' + timeout + 'ms'));
          return;
        }
        setTimeout(check, interval);
      })();
    });
  }

  function onFrame(fn) {
    var stopped = false;
    function loop(ts) {
      if (stopped) return;
      try {
        fn(ts);
      } catch (e) {
        record('error', 'frame', ['帧回调执行失败: ' + stringify(e)]);
        stopped = true;
        return;
      }
      requestAnimationFrame(loop);
    }
    requestAnimationFrame(loop);
    return function () { stopped = true; };
  }

  /* ------------------------------------------------------------------ *
   * 运行时事件 / 变量监听 / 音频与图片
   * ------------------------------------------------------------------ */

  var BROADCAST_LISTENERS = [];
  var CLICK_LISTENERS = [];
  var STOP_LISTENERS = [];
  var stopNotifyAt = 0;

  function reportCallbackError(source, error) {
    record('error', source, ['事件回调执行失败: ' + stringify(error)]);
  }

  function notifyStopListeners() {
    var now = Date.now();
    if (now - stopNotifyAt < 100) return;
    stopNotifyAt = now;
    STOP_LISTENERS.slice().forEach(function (fn) {
      try {
        fn();
      } catch (e) {
        reportCallbackError('runtime', e);
      }
    });
  }

  // 拦截 runtime.startHats，在不改变原行为的前提下观察广播与角色点击
  function installRuntimeHooks() {
    var runtime = getRuntime();
    if (!runtime || runtime.__cmlRuntimeHooked) return !!runtime;
    runtime.__cmlRuntimeHooked = true;

    if (typeof runtime.startHats === 'function') {
      var originalStartHats = runtime.startHats;
      runtime.startHats = function (opcode, matchFields) {
        var result = originalStartHats.apply(runtime, arguments);
        try {
          if (opcode === 'event_whenbroadcastreceived') {
            var broadcast = matchFields && matchFields.BROADCAST_OPTION;
            BROADCAST_LISTENERS.slice().forEach(function (entry) {
              if (entry.name && entry.name !== broadcast) return;
              try {
                entry.fn(broadcast, runtime);
              } catch (e) {
                reportCallbackError('runtime', e);
              }
            });
          } else if (opcode === 'event_whenthisspriteclicked') {
            var targetName = matchFields && matchFields.TARGET_NAME;
            CLICK_LISTENERS.slice().forEach(function (entry) {
              if (entry.target && entry.target !== targetName) return;
              try {
                entry.fn(targetName, runtime);
              } catch (e) {
                reportCallbackError('runtime', e);
              }
            });
          }
        } catch (e) {
          reportCallbackError('runtime', e);
        }
        return result;
      };
    }

    if (typeof runtime.on === 'function') {
      runtime.on('PROJECT_RUN_STOP', notifyStopListeners);
      runtime.on('PROJECT_STOP_ALL', notifyStopListeners);
    }
    return true;
  }

  function whenRuntimeReady(callback) {
    var runtime = getRuntime();
    if (runtime) {
      callback(runtime);
      return null;
    }
    return on('afterProjectLoad', function () { callback(getRuntime()); });
  }

  function onRuntime(type, fn) {
    if (!type || typeof fn !== 'function') return function () {};
    var eventName = String(type);

    function handler(data) {
      try {
        fn(data, getRuntime());
      } catch (e) {
        reportCallbackError('runtime', e);
      }
    }

    var attached = false;
    function attach() {
      var runtime = getRuntime();
      if (!runtime || typeof runtime.on !== 'function' || attached) return;
      runtime.on(eventName, handler);
      attached = true;
    }

    attach();
    var cancelAttach = attached ? null : whenRuntimeReady(attach);

    return function () {
      if (cancelAttach) cancelAttach();
      var runtime = getRuntime();
      if (runtime && typeof runtime.off === 'function') {
        try {
          runtime.off(eventName, handler);
        } catch (e) { /* 忽略 */ }
      }
      attached = false;
    };
  }

  // 监听广播：name 传空字符串表示监听所有广播
  function onBroadcast(name, fn) {
    if (typeof fn !== 'function') return function () {};
    var entry = { name: String(name || ''), fn: fn };
    BROADCAST_LISTENERS.push(entry);
    installRuntimeHooks();
    return function () {
      var index = BROADCAST_LISTENERS.indexOf(entry);
      if (index !== -1) BROADCAST_LISTENERS.splice(index, 1);
    };
  }

  // 监听角色被点击：target 传空字符串表示监听所有角色
  function onTargetClick(target, fn) {
    if (typeof fn !== 'function') return function () {};
    var entry = { target: String(target || ''), fn: fn };
    CLICK_LISTENERS.push(entry);
    installRuntimeHooks();
    var cancelAttach = whenRuntimeReady(installRuntimeHooks);
    return function () {
      if (cancelAttach) cancelAttach();
      var index = CLICK_LISTENERS.indexOf(entry);
      if (index !== -1) CLICK_LISTENERS.splice(index, 1);
    };
  }

  function onProjectStop(fn) {
    if (typeof fn !== 'function') return function () {};
    STOP_LISTENERS.push(fn);
    installRuntimeHooks();
    var cancelAttach = whenRuntimeReady(installRuntimeHooks);
    return function () {
      if (cancelAttach) cancelAttach();
      var index = STOP_LISTENERS.indexOf(fn);
      if (index !== -1) STOP_LISTENERS.splice(index, 1);
    };
  }

  // 监听变量变化：回调参数为 (新值, 旧值)
  function watchVariable(targetName, name, fn) {
    if (!name || typeof fn !== 'function') return function () {};
    var started = false;
    var previous;
    return onFrame(function () {
      var value = getVariable(targetName, name);
      if (!started) {
        started = true;
        previous = value;
        return;
      }
      if (value === previous) return;
      var oldValue = previous;
      previous = value;
      try {
        fn(value, oldValue);
      } catch (e) {
        reportCallbackError('watch', e);
      }
    });
  }

  function playResolvedSound(url) {
    if (!url) return null;
    try {
      var audio = new Audio(url);
      var played = audio.play();
      if (played && typeof played.catch === 'function') {
        played.catch(function (e) {
          record('warn', 'audio', ['声音播放失败: ' + stringify(e)]);
        });
      }
      return audio;
    } catch (e) {
      record('error', 'audio', ['无法播放声音: ' + stringify(e)]);
      return null;
    }
  }

  function playSound(src) {
    return playResolvedSound(resolveURL('/', src));
  }

  function preloadResolvedImage(url) {
    return new Promise(function (resolve, reject) {
      if (!url) {
        reject(new Error('图片地址为空'));
        return;
      }
      var image = new Image();
      image.onload = function () { resolve(image); };
      image.onerror = function () { reject(new Error('图片加载失败: ' + url)); };
      image.src = url;
    });
  }

  function preloadImage(src) {
    return preloadResolvedImage(resolveURL('/', src));
  }

  /* ------------------------------------------------------------------ *
   * 时间 / 样式 / 存储 / 悬浮按钮
   * ------------------------------------------------------------------ */

  function sleep(ms) {
    return new Promise(function (resolve) {
      setTimeout(resolve, Math.max(0, Number(ms) || 0));
    });
  }

  function every(ms, fn) {
    var delay = Math.max(16, Number(ms) || 1000);
    var id = setInterval(function () {
      try {
        fn();
      } catch (e) {
        record('error', 'every', ['定时回调执行失败: ' + stringify(e)]);
        clearInterval(id);
      }
    }, delay);
    return function () { clearInterval(id); };
  }

  function injectCSS(css) {
    var style = document.createElement('style');
    style.setAttribute('data-cml-style', '1');
    style.textContent = String(css == null ? '' : css);
    (document.head || document.documentElement).appendChild(style);
    return function () {
      if (style.parentNode) style.parentNode.removeChild(style);
    };
  }

  function createStorage(namespace) {
    var prefix = 'cmlmod:' + GAME_ID + ':' + namespace + ':';
    function get(key, fallback) {
      try {
        var raw = window.localStorage.getItem(prefix + key);
        if (raw === null) return fallback;
        return JSON.parse(raw);
      } catch (e) {
        return fallback;
      }
    }
    return {
      get: get,
      set: function (key, value) {
        try {
          window.localStorage.setItem(prefix + key, JSON.stringify(value));
          return true;
        } catch (e) {
          record('warn', 'storage', ['写入失败: ' + stringify(e)]);
          return false;
        }
      },
      remove: function (key) {
        try { window.localStorage.removeItem(prefix + key); } catch (e) { /* 忽略 */ }
      },
      clear: function () {
        try {
          var keys = [];
          for (var i = 0; i < window.localStorage.length; i++) {
            var key = window.localStorage.key(i);
            if (key && key.indexOf(prefix) === 0) keys.push(key);
          }
          keys.forEach(function (key) { window.localStorage.removeItem(key); });
        } catch (e) { /* 忽略 */ }
      },
      keys: function () {
        var result = [];
        try {
          for (var i = 0; i < window.localStorage.length; i++) {
            var key = window.localStorage.key(i);
            if (key && key.indexOf(prefix) === 0) result.push(key.slice(prefix.length));
          }
        } catch (e) { /* 忽略 */ }
        return result;
      }
    };
  }

  var buttonSlot = null;

  function addButton(label, onClick) {
    if (!document.body) return function () {};
    if (!buttonSlot) {
      buttonSlot = document.createElement('div');
      buttonSlot.id = 'cml-buttons';
      buttonSlot.style.cssText = 'position:fixed;left:12px;bottom:12px;z-index:2147483646;' +
        'display:flex;flex-direction:column;gap:8px;';
      document.body.appendChild(buttonSlot);
    }
    var btn = document.createElement('button');
    btn.type = 'button';
    btn.textContent = String(label == null ? 'Button' : label);
    btn.style.cssText = 'background:rgba(0,0,0,.78);color:#fff;border:1px solid rgba(255,255,255,.24);' +
      'border-radius:999px;padding:7px 14px;font:13px sans-serif;cursor:pointer;' +
      'box-shadow:0 4px 14px rgba(0,0,0,.35);';
    btn.addEventListener('click', function (e) {
      e.preventDefault();
      try {
        if (typeof onClick === 'function') onClick(btn);
      } catch (err) {
        record('error', 'button', ['按钮回调执行失败: ' + stringify(err)]);
      }
    });
    buttonSlot.appendChild(btn);
    return function () {
      if (btn.parentNode) btn.parentNode.removeChild(btn);
    };
  }

  /* ------------------------------------------------------------------ *
   * 声明式补丁
   * ------------------------------------------------------------------ */

  function applyPatches(project, patches) {
    var count = 0;
    patches.forEach(function (p) {
      if (!p || !project || !project.targets) return;

      (p.setVariables || []).forEach(function (rule) {
        project.targets.forEach(function (target) {
          if (rule.target && target.name !== rule.target) return;
          var vars = target.variables || {};
          Object.keys(vars).forEach(function (id) {
            if (vars[id] && vars[id][0] === rule.name) {
              vars[id][1] = rule.value;
              count++;
            }
          });
        });
      });

      // 复用同一角色内已有造型的资源（不修改磁盘文件，仅改工程引用）
      (p.setCostumes || []).forEach(function (rule) {
        if (!rule || !rule.copyFrom || !rule.name) return;
        project.targets.forEach(function (target) {
          if (rule.target && target.name !== rule.target) return;
          var costumes = target.costumes || [];
          var source = null;
          costumes.forEach(function (costume) {
            if (costume && costume.name === rule.copyFrom) source = costume;
          });
          if (!source) return;
          costumes.forEach(function (costume) {
            if (!costume || costume.name !== rule.name) return;
            costume.assetId = source.assetId;
            costume.dataFormat = source.dataFormat;
            costume.md5ext = source.md5ext;
            if (source.rotationCenterX !== undefined) costume.rotationCenterX = source.rotationCenterX;
            if (source.rotationCenterY !== undefined) costume.rotationCenterY = source.rotationCenterY;
            count++;
          });
        });
      });

      // 复用同一角色内已有声音的资源
      (p.setSounds || []).forEach(function (rule) {
        if (!rule || !rule.copyFrom || !rule.name) return;
        project.targets.forEach(function (target) {
          if (rule.target && target.name !== rule.target) return;
          var sounds = target.sounds || [];
          var source = null;
          sounds.forEach(function (sound) {
            if (sound && sound.name === rule.copyFrom) source = sound;
          });
          if (!source) return;
          sounds.forEach(function (sound) {
            if (!sound || sound.name !== rule.name) return;
            sound.assetId = source.assetId;
            sound.dataFormat = source.dataFormat;
            sound.md5ext = source.md5ext;
            if (source.rate !== undefined) sound.rate = source.rate;
            if (source.sampleCount !== undefined) sound.sampleCount = source.sampleCount;
            count++;
          });
        });
      });

      // 移除角色（舞台永远保留）
      (p.removeTargets || []).forEach(function (name) {
        if (!name) return;
        project.targets = project.targets.filter(function (target) {
          if (target.isStage || target.name !== name) return true;
          count++;
          return false;
        });
      });
    });
    return count;
  }

  /* ------------------------------------------------------------------ *
   * 模组加载
   * ------------------------------------------------------------------ */

  // 根据 mod.json 的 settings 声明与用户已保存值构建只读配置对象。
  // 未声明 settings 或未保存过值时，回退到 schema 中的 default。
  function createSettings(mod) {
    var schema = (mod.manifest && Array.isArray(mod.manifest.settings)) ? mod.manifest.settings : [];
    var saved = mod.settingsValues || {};
    var values = {};

    schema.forEach(function (item) {
      if (!item || typeof item.id !== 'string') return;
      var value = item['default'];
      if (Object.prototype.hasOwnProperty.call(saved, item.id)) value = saved[item.id];
      values[item.id] = value;
    });

    return {
      schema: schema,
      get: function (key, fallback) {
        return Object.prototype.hasOwnProperty.call(values, key) ? values[key] : fallback;
      },
      has: function (key) { return Object.prototype.hasOwnProperty.call(values, key); },
      all: function () {
        var copy = {};
        Object.keys(values).forEach(function (key) { copy[key] = values[key]; });
        return copy;
      }
    };
  }

  function createModApi(mod) {
    mod.hooks = {};
    mod.patches = [];

    var api = {
      id: mod.id,
      name: mod.name,
      version: API_VERSION,
      features: FEATURES,
      hasFeature: function (name) { return FEATURES.indexOf(name) !== -1; },
      gameId: GAME_ID,
      baseUrl: mod.baseUrl,
      manifest: mod.manifest,
      settings: createSettings(mod),
      get vm() { return getVM(); },
      get runtime() { return getRuntime(); },
      log: function () { record('log', mod.id, toArray(arguments)); },
      info: function () { record('info', mod.id, toArray(arguments)); },
      warn: function () { record('warn', mod.id, toArray(arguments)); },
      error: function () { record('error', mod.id, toArray(arguments)); },
      debug: function () { record('debug', mod.id, toArray(arguments)); },
      toast: function (msg) { toast('[' + mod.name + '] ' + msg); },
      on: function (name, fn) {
        if (!mod.hooks[name]) mod.hooks[name] = [];
        mod.hooks[name].push(fn);
        return api;
      },
      off: function (name, fn) {
        var list = mod.hooks[name];
        if (!list) return api;
        if (!fn) {
          mod.hooks[name] = [];
          return api;
        }
        var idx = list.indexOf(fn);
        if (idx !== -1) list.splice(idx, 1);
        return api;
      },
      once: function (name, fn) {
        function wrapper(arg) {
          api.off(name, wrapper);
          return fn(arg);
        }
        return api.on(name, wrapper);
      },
      emit: emit,
      onBeforeProjectLoad: function (fn) { return api.on('beforeProjectLoad', fn); },
      onReady: function (fn) { return api.on('afterProjectLoad', fn); },
      onStart: function (fn) { return api.on('gameStart', fn); },
      onFrame: onFrame,
      onRuntime: onRuntime,
      onBroadcast: onBroadcast,
      onTargetClick: onTargetClick,
      onProjectStop: onProjectStop,
      watchVariable: watchVariable,
      playSound: function (path) { return playResolvedSound(resolveURL(mod.baseUrl, path)); },
      preloadImage: function (path) { return preloadResolvedImage(resolveURL(mod.baseUrl, path)); },
      patch: function (p) { mod.patches.push(p); return api; },
      getVariable: getVariable,
      setVariable: setVariable,
      hasVariable: hasVariable,
      listVariables: listVariables,
      getTarget: getTarget,
      getTargets: getTargets,
      getStage: getStage,
      waitFor: waitFor,
      wait: sleep,
      sleep: sleep,
      every: every,
      injectCSS: injectCSS,
      storage: createStorage(mod.id),
      addButton: addButton,
      getModURL: function (path) { return resolveURL(mod.baseUrl, path); },
      fetchText: function (path) {
        var url = resolveURL(mod.baseUrl, path);
        return fetch(url, { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
          if (!r.ok) throw new Error('HTTP ' + r.status + ' for ' + url);
          return r.text();
        });
      },
      fetchJSON: function (path) {
        return api.fetchText(path).then(function (text) { return JSON.parse(text); });
      }
    };

    return api;
  }

  function loadMod(desc) {
    var base = desc.baseUrl || ('/hosted/mods/' + GAME_ID + '/' + desc.id + '/');
    var url = resolveURL(base, desc.entry || 'main.js');
    record('debug', 'loader', '拉取模组 ' + desc.id + ' → ' + url);

    return fetch(url, { cache: 'no-store', credentials: 'same-origin' })
      .then(function (r) {
        if (!r.ok) throw new Error('entry HTTP ' + r.status);
        return r.text();
      })
      .then(function (code) {
        var mod = {
          id: desc.id,
          name: desc.name || desc.id,
          manifest: desc,
          baseUrl: base,
          settingsValues: desc.settingsValues || {}
        };
        var api = createModApi(mod);
        var fn = new Function('CML', code);
        return Promise.resolve(fn(api)).then(function () {
          state.mods.push(mod);
          record('info', 'loader', '模组已加载: ' + mod.id);
          refreshBadge();
        });
      })
      .catch(function (e) {
        state.errors.push({ id: desc.id, error: String(e) });
        record('error', desc.id, ['模组加载失败: ' + stringify(e)]);
        refreshBadge();
      });
  }

  function decodeProject(data) {
    if (data instanceof ArrayBuffer) return JSON.parse(new TextDecoder('utf-8').decode(new Uint8Array(data)));
    if (ArrayBuffer.isView(data)) return JSON.parse(new TextDecoder('utf-8').decode(data));
    if (typeof data === 'string') return JSON.parse(data);
    if (data && typeof data === 'object') return data;
    throw new Error('unsupported project data');
  }

  function prepare(original) {
    return fetch('/api/v1/games/' + GAME_ID + '/mods', { cache: 'no-store', credentials: 'same-origin' })
      .then(function (r) {
        if (!r.ok) throw new Error('mod list HTTP ' + r.status);
        return r.json();
      })
      .then(function (info) {
        var list = (info.mods || []).slice().sort(function (a, b) {
          return (a.order || 0) - (b.order || 0);
        });
        record('info', 'loader', '待加载模组数量: ' + list.length);
        return list.reduce(function (chain, desc) {
          return chain.then(function () { return loadMod(desc); });
        }, Promise.resolve());
      })
      .then(function () {
        // 没有模组时直接交还原版数据，避免任何额外风险
        if (!state.mods.length && !GLOBAL_PATCHES.length) return original;

        var project = decodeProject(original);
        state.project = project;
        return runHooks('beforeProjectLoad', project).then(function () {
          var patches = GLOBAL_PATCHES.slice();
          state.mods.forEach(function (mod) {
            if (mod.manifest && mod.manifest.patch) patches.push(mod.manifest.patch);
            (mod.patches || []).forEach(function (p) { patches.push(p); });
          });
          state.patches = applyPatches(project, patches);
          record('info', 'loader', '声明式补丁已应用: ' + state.patches);
          refreshBadge();
          return project;
        });
      })
      .catch(function (e) {
        record('warn', 'loader', '加载流程异常，回退原版游戏: ' + stringify(e));
        state.errors.push({ id: 'pipeline', error: String(e) });
        refreshBadge();
        return original;
      });
  }

  function install() {
    if (!window.Scaffolding || !window.Scaffolding.Scaffolding) {
      record('warn', 'loader', '未找到 Scaffolding，加载器进入待机状态');
      refreshBadge();
      return false;
    }

    var proto = window.Scaffolding.Scaffolding.prototype;
    if (proto.__cmlPatched) return true;
    proto.__cmlPatched = true;

    var originalLoadProject = proto.loadProject;

    proto.loadProject = function (data) {
      var self = this;
      return prepare(data)
        .then(function (ready) { return originalLoadProject.call(self, ready); })
        .then(function (result) {
          var runtime = getRuntime();
          installRuntimeHooks();
          if (runtime && runtime.once) {
            runtime.once('PROJECT_START', function () {
              if (state.started) return;
              state.started = true;
              record('info', 'loader', '游戏已启动，执行 gameStart 钩子');
              runHooks('gameStart');
            });
          }
          return runHooks('afterProjectLoad').then(function () { return result; });
        });
    };

    record('info', 'loader', '加载器已就绪: ' + GAME_ID);
    return true;
  }

  /* ------------------------------------------------------------------ *
   * 全局 API
   * ------------------------------------------------------------------ */

  var consoleApi = {
    open: openConsole,
    close: closeConsole,
    toggle: toggleConsole,
    clear: clearLogs,
    copy: copyLogs,
    isOpen: function () { return state.consoleOpen; },
    logs: function () { return state.logs.slice(); }
  };

  var CML = {
    version: API_VERSION,
    features: FEATURES,
    hasFeature: function (name) { return FEATURES.indexOf(name) !== -1; },
    gameId: GAME_ID,
    state: state,
    get mods() { return state.mods; },
    get project() { return state.project; },
    get vm() { return getVM(); },
    get runtime() { return getRuntime(); },
    console: consoleApi,
    on: on,
    off: off,
    once: once,
    emit: emit,
    onBeforeProjectLoad: function (fn) { return on('beforeProjectLoad', fn); },
    onReady: function (fn) { return on('afterProjectLoad', fn); },
    onStart: function (fn) { return on('gameStart', fn); },
    onFrame: onFrame,
    onRuntime: onRuntime,
    onBroadcast: onBroadcast,
    onTargetClick: onTargetClick,
    onProjectStop: onProjectStop,
    watchVariable: watchVariable,
    playSound: playSound,
    preloadImage: preloadImage,
    log: function () { return record('log', 'global', toArray(arguments)); },
    info: function () { return record('info', 'global', toArray(arguments)); },
    warn: function () { return record('warn', 'global', toArray(arguments)); },
    error: function () { return record('error', 'global', toArray(arguments)); },
    debug: function () { return record('debug', 'global', toArray(arguments)); },
    toast: toast,
    getVariable: getVariable,
    setVariable: setVariable,
    hasVariable: hasVariable,
    listVariables: listVariables,
    getTarget: getTarget,
    getTargets: getTargets,
    getStage: getStage,
    waitFor: waitFor,
    wait: sleep,
    sleep: sleep,
    every: every,
    injectCSS: injectCSS,
    storage: createStorage('global'),
    addButton: addButton,
    patch: function (p) { GLOBAL_PATCHES.push(p); return CML; },
    applyPatches: applyPatches,
    getModURL: function (modId, path) {
      return resolveURL('/hosted/mods/' + GAME_ID + '/' + modId + '/', path);
    }
  };

  window.CML = CML;

  // 捕获页面级未处理错误，便于在控制台中排查
  if (window.addEventListener) {
    window.addEventListener('error', function (event) {
      if (!event || !event.message) return;
      record('error', 'page', event.message + ' @ ' + (event.filename || '') + ':' + (event.lineno || 0));
    });
    window.addEventListener('unhandledrejection', function (event) {
      record('error', 'page', ['未处理的 Promise 拒绝: ' + stringify(event.reason)]);
    });
  }

  install();

  if (DEBUG) {
    setTimeout(function () { openConsole(); }, 0);
  }
})();
