# IAM roles for the aws credential provider

These are the IAM policies behind `03-spokecluster-aws.yaml`. The hub cluster `hub1` runs in account `111111111111`, region `us-west-2`. The spokes `spoke-a` and `spoke-b` run in account `222222222222`. The provider runs as the ServiceAccount `credential-provider-aws` in `vela-system`.

The chain for one request is: hub role, then the optional account role, then the spoke role. The provider calls `sts:AssumeRole` on the spoke role with the external ID and the session tag `vela-cluster=<SpokeCluster name>`. With the spoke role's credentials it calls `eks:DescribeCluster` and presigns the EKS token. Each assumed session lasts 900 seconds; the session name is `vela-<SpokeCluster name>`.

The external ID used below is `us-west-2/111111111111/hub1/vela-system/credential-provider-aws`, that is `<hub region>/<hub account>/<hub cluster>/<namespace>/<provider ServiceAccount>`. You choose it; the provider sends it unchanged, and only the trust policies enforce it.

## Hub role trust: Pod Identity

Role `vela-credential-provider-podid`. Bind it with a Pod Identity association for `vela-system/credential-provider-aws` (see `04-credential-provider-aws-install.yaml`).

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "Service": "pods.eks.amazonaws.com" },
      "Action": ["sts:AssumeRole", "sts:TagSession"]
    }
  ]
}
```

## Hub role trust: IRSA

Role `vela-credential-provider-irsa`, set as `irsa.roleArn` in the provider chart. The principal is the hub cluster's IAM OIDC provider; replace `EXAMPLED539D4633E53DE1B71EXAMPLE` with its ID (`aws eks describe-cluster --name hub1 --query cluster.identity.oidc.issuer`).

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": {
        "Federated": "arn:aws:iam::111111111111:oidc-provider/oidc.eks.us-west-2.amazonaws.com/id/EXAMPLED539D4633E53DE1B71EXAMPLE"
      },
      "Action": "sts:AssumeRoleWithWebIdentity",
      "Condition": {
        "StringEquals": {
          "oidc.eks.us-west-2.amazonaws.com/id/EXAMPLED539D4633E53DE1B71EXAMPLE:sub": "system:serviceaccount:vela-system:credential-provider-aws",
          "oidc.eks.us-west-2.amazonaws.com/id/EXAMPLED539D4633E53DE1B71EXAMPLE:aud": "sts.amazonaws.com"
        }
      }
    }
  ]
}
```

One hub role may trust both principals, so a single role works for either identity. Two roles, as here, let you see in CloudTrail which identity made a call.

## Hub role permission policy

Attach to each hub role. It may assume the spoke roles and tag their sessions. Narrow `Resource` to the roles that hub role really serves.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["sts:AssumeRole", "sts:TagSession"],
      "Resource": "arn:aws:iam::222222222222:role/vela-spoke-*"
    }
  ]
}
```

## Spoke role trust

Role `vela-spoke-a`, for the SpokeCluster `spoke-a`. The first statement requires the external ID and the session tag; the second allows the tag itself. Without the `sts:TagSession` statement, AssumeRole is denied because the provider always sends the tag. For `spoke-b` (IRSA), name `vela-credential-provider-irsa` as the principal and `spoke-b` as the tag value.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:AssumeRole",
      "Condition": {
        "StringEquals": {
          "sts:ExternalId": "us-west-2/111111111111/hub1/vela-system/credential-provider-aws",
          "aws:RequestTag/vela-cluster": "spoke-a"
        }
      }
    },
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:TagSession",
      "Condition": {
        "StringEquals": { "aws:RequestTag/vela-cluster": "spoke-a" }
      }
    }
  ]
}
```

The tag value is the SpokeCluster name (the name cluster-gateway uses for the spoke), not the EKS cluster name in `config.clusterName`.

## Spoke role permission policy

Only `eks:DescribeCluster` on its own cluster. Everything the role may do inside the cluster comes from Kubernetes RBAC on the spoke (`13-eks-spoke-authorization.yaml`, `09-spoke-least-privilege-rbac.yaml`), not from IAM.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "eks:DescribeCluster",
      "Resource": "arn:aws:eks:us-west-2:222222222222:cluster/spoke-a"
    }
  ]
}
```

## Variant: one role shared by several spokes of an account

Role `vela-spoke-shared`, used by `11-spokecluster-provider-configfrom.yaml`. The trust policy lists every SpokeCluster name the role serves. The provider's `allowedRoles` must list the role by its full ARN. Isolation is weaker than with one role per spoke: any of the listed spokes' configs can use the role. Its permission policy lists every cluster ARN in `Resource`.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:AssumeRole",
      "Condition": {
        "StringEquals": {
          "sts:ExternalId": "us-west-2/111111111111/hub1/vela-system/credential-provider-aws",
          "aws:RequestTag/vela-cluster": ["spoke-c", "spoke-d"]
        }
      }
    },
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:TagSession",
      "Condition": {
        "StringEquals": { "aws:RequestTag/vela-cluster": ["spoke-c", "spoke-d"] }
      }
    }
  ]
}
```

## Optional: an account role first (`accountRoleArn`)

Use it when the spoke account wants its spoke roles to trust a role in its own account rather than the hub role. Set `accountRoleArn` in the spoke config. The provider then:

1. checks that both `accountRoleArn` and `roleArn` are on `allowedRoles`;
2. assumes `accountRoleArn` with the hub credentials, with the same external ID and session name and without a session tag of its own;
3. assumes `roleArn` with the account role's credentials, with the external ID and the `vela-cluster` tag.

So the account role trusts the hub role and requires the external ID:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:AssumeRole",
      "Condition": {
        "StringEquals": {
          "sts:ExternalId": "us-west-2/111111111111/hub1/vela-system/credential-provider-aws"
        }
      }
    },
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::111111111111:role/vela-credential-provider-podid" },
      "Action": "sts:TagSession"
    }
  ]
}
```

The `sts:TagSession` statement is needed with Pod Identity: the hub session carries session tags, and AWS passes them on to the roles assumed from it. The account-role chain has not yet been tested against real AWS.

The account role's permission policy allows `sts:AssumeRole` and `sts:TagSession` on the spoke roles. The spoke role keeps the statements from [Spoke role trust](#spoke-role-trust), external ID and `vela-cluster` tag conditions included, but names the account role as its principal instead of the hub role:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::222222222222:role/vela-account-entry" },
      "Action": "sts:AssumeRole",
      "Condition": {
        "StringEquals": {
          "sts:ExternalId": "us-west-2/111111111111/hub1/vela-system/credential-provider-aws",
          "aws:RequestTag/vela-cluster": "spoke-a"
        }
      }
    },
    {
      "Effect": "Allow",
      "Principal": { "AWS": "arn:aws:iam::222222222222:role/vela-account-entry" },
      "Action": "sts:TagSession",
      "Condition": {
        "StringEquals": { "aws:RequestTag/vela-cluster": "spoke-a" }
      }
    }
  ]
}
```

In the [hub role permission policy](#hub-role-permission-policy), `Resource` becomes the account role ARN (`arn:aws:iam::222222222222:role/vela-account-entry`) instead of the spoke roles: the hub role needs `sts:AssumeRole` and `sts:TagSession` only on the account role.
