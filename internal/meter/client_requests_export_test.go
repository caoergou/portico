package meter

// ClientRequestQueries are the two reads of FindClientRequest.
var ClientRequestQueries = []string{clientRequestsSQL + clientRequestsOrder, clientRequestsSQL + mayBeAnswered + clientRequestsOrder}
