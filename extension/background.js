// The extension is the web app (index.html) in its own tab. This worker adds
// the toolbar button and a "Read with steg" item on images, which opens the
// app with the image's URL; the app downloads it, asking for permission to
// read from that site the first time.
'use strict';

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.create({ id: 'steg-read', title: 'Read with steg', contexts: ['image'] });
});

chrome.contextMenus.onClicked.addListener((info) => {
  if (info.menuItemId !== 'steg-read' || !info.srcUrl) return;
  chrome.tabs.create({ url: 'index.html?src=' + encodeURIComponent(info.srcUrl) });
});

chrome.action.onClicked.addListener(() => {
  chrome.tabs.create({ url: 'index.html' });
});
