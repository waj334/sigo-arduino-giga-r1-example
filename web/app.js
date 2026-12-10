function byId(id) { return document.getElementById(id); }
function statusText(text) { byId('status').textContent = text; }

function request(path, payload, done) {
  var xhr = new XMLHttpRequest();
  xhr.open(payload ? 'POST' : 'GET', path, true);
  xhr.timeout = 10000;
  xhr.onload = function () {
    var data;
    try { data = JSON.parse(xhr.responseText); }
    catch (err) { statusText('Unexpected response from device.'); return; }
    if (xhr.status !== 200) { statusText(data.error || 'Request failed.'); return; }
    done(data);
  };
  xhr.onerror = xhr.ontimeout = function () { statusText('Could not reach the device.'); };
  if (payload) xhr.setRequestHeader('Content-Type', 'application/json');
  xhr.send(payload ? JSON.stringify(payload) : null);
}

function chosenColor() {
  var hex = byId('color').value.replace(/^#/, '').toUpperCase();
  return /^[0-9A-F]{6}$/.test(hex) ? '#' + hex : '';
}
function preview() {
  byId('preview').style.backgroundColor = chosenColor() || 'transparent';
}
function selectColor(value) {
  byId('color').value = value;
  preview();
}

var buttons = byId('palette').getElementsByTagName('button');
for (var i = 0; i < buttons.length; i++) {
  buttons[i].onclick = function () { selectColor(this.value); };
  buttons[i].onkeydown = function (event) {
    var step = {37:-1, 39:1, 38:-5, 40:5}[event.keyCode];
    if (!step) return;
    for (var j = 0; j < buttons.length; j++) {
      if (buttons[j] === this && buttons[j + step]) {
        event.preventDefault();
        buttons[j + step].focus();
        return;
      }
    }
  };
}
byId('color').oninput = preview;
byId('mode').onchange = function () {
  request('/api/mode', {mode:this.value}, function (state) {
    statusText('Mode: ' + state.mode);
  });
};
byId('apply').onclick = function () {
  var color = chosenColor();
  if (!color) { statusText('Enter six hex digits, such as #20A0FF.'); return; }
  request('/api/color', {color:color, led:byId('led').checked, screen:byId('screen').checked}, function (state) {
    byId('mode').value = state.mode;
    statusText('Applied ' + color);
  });
};
preview();
request('/api/state', null, function (state) {
  byId('mode').value = state.mode;
  selectColor(state.color);
  statusText('Mode: ' + state.mode);
});
