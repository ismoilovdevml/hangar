// Sets the colour theme before the first paint (index.html loads it
// synchronously), so a Dusk user does not see a light page first. The app
// keeps it in effect afterwards (src/lib/theme.ts, same storage key).
(function () {
  var dusk = false;
  try {
    var v = window.localStorage.getItem('hangar:theme');
    dusk = v === 'dusk' || (v !== 'dawn' && !!window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  } catch (e) {
    dusk = !!window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
  }
  if (dusk) document.documentElement.setAttribute('data-theme', 'dusk');
})();
