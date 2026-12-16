// Approves the sign-in code the app shows, as the console's approval page does: the seeded session through the server's
// plain HTTP listener (TestE2EServe's own address), with the origin the server checks.
var code = CODE.replace(/^.*Sign-in code\s*/i, '').replace(/\s+/g, '');
var response = http.post(INTERNAL + '/v1/auth/device/requests/' + code + '/approve', {
  headers: { 'Cookie': '__Host-pb-session=' + SESSION + '; __Host-pb-csrf=' + CSRF, 'X-CSRF-Token': CSRF, 'Origin': ORIGIN },
  body: '',
});
console.log('APPROVE ' + code + ' status ' + response.status);
if (response.status >= 300) throw new Error('the server refused to approve ' + code + ': ' + response.status + ' ' + response.body);
