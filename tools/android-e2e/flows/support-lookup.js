// Is the gateway error page's support reference findable on the server? Logged, not asserted: the table records it.
var reference = REFERENCE.replace(/^.*(support_[A-Za-z0-9_-]+).*$/s, '$1');
var response = http.get(INTERNAL + '/v1/support/' + reference, {
  headers: { 'Cookie': '__Host-pb-session=' + SESSION + '; __Host-pb-csrf=' + CSRF, 'X-CSRF-Token': CSRF, 'Origin': ORIGIN },
});
console.log('SUPPORT_LOOKUP ' + reference + ' status ' + response.status + ' ' + String(response.body).substring(0, 120));
