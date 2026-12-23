# pintu.computer

Plain files in `public/`, served by Cloudflare. To publish them (needs the
[cf CLI](https://developers.cloudflare.com/cf/) and access to the account):

```sh
cd site && npm ci && npx cf deploy public
```

`node test/e2e/site.mjs` makes the pictures from the app itself.
